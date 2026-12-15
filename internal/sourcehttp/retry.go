// Package sourcehttp retries idempotent source fetches, including interrupted bodies.
package sourcehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	attempts          = 5
	initialBackoff    = 10 * time.Second
	maximumBackoffSum = 5 * time.Minute
)

type retryLogKey struct{}

// WithRetryLog sends retry notices to the current job's log.
func WithRetryLog(ctx context.Context, log io.Writer) context.Context {
	if log == nil {
		return ctx
	}
	return context.WithValue(ctx, retryLogKey{}, log)
}

// Fetch retries a bodyless GET or HEAD, and closes every response it opens.
// The read callback must leave local output safe to retry if a body read fails.
func Fetch[T any](client *http.Client, req *http.Request, read func(*http.Response) (T, error)) (T, error) {
	return fetch(client, req, read, wait)
}

func fetch[T any](client *http.Client, req *http.Request, read func(*http.Response) (T, error),
	pause func(context.Context, time.Duration) error) (T, error) {
	ctx := req.Context()
	log, _ := ctx.Value(retryLogKey{}).(io.Writer)
	var zero T
	remaining := maximumBackoffSum
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		value, retryAfter, transient, err := fetchOnce(client, req, read)
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !transient || attempt == attempts {
			return value, err
		}
		delay := max(backoff(attempt), retryAfter)
		if delay > remaining {
			return zero, fmt.Errorf("%w (retry delay %s exceeds the remaining wait budget of %s)", err, delay, remaining)
		}
		if log != nil {
			_, _ = fmt.Fprintf(log, "Retrying %s %s%s in %s (attempt %d/%d): %v\n",
				req.Method, req.URL.Host, req.URL.EscapedPath(), delay.Round(time.Millisecond), attempt+1, attempts, err)
		}
		if err := pause(ctx, delay); err != nil {
			return zero, err
		}
		remaining -= delay
	}
}

func fetchOnce[T any](client *http.Client, req *http.Request, read func(*http.Response) (T, error)) (T, time.Duration, bool, error) {
	var zero T
	response, err := client.Do(req.Clone(req.Context()))
	if err != nil {
		return zero, 0, transientTransport(err), err
	}
	defer response.Body.Close()
	status := response.StatusCode
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 && status <= 599 {
		return zero, parseRetryAfter(response.Header.Get("Retry-After"), time.Now()), true,
			fmt.Errorf("%s %s%s returned HTTP %d", req.Method, req.URL.Host, req.URL.EscapedPath(), status)
	}
	response.Body = &remoteBody{response.Body}
	value, err := read(response)
	var interrupted *bodyError
	return value, 0, (status < 400 || status >= 500) && errors.As(err, &interrupted), err
}

func backoff(attempt int) time.Duration {
	base := initialBackoff << (attempt - 1)
	return base - base/5 + rand.N(2*(base/5)+1)
}

func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	seconds, err := strconv.ParseUint(header, 10, 64)
	if errors.Is(err, strconv.ErrRange) || seconds > uint64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64)
	}
	if err == nil {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(header); err == nil {
		return max(0, until.Sub(now))
	}
	return 0
}

func transientTransport(err error) bool {
	var network net.Error
	var dns *net.DNSError
	return errors.As(err, &network) && network.Timeout() ||
		errors.As(err, &dns) && dns.IsTemporary ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ETIMEDOUT)
}

// Mark errors at the network read boundary so a local write failure never looks like a broken transfer.
type remoteBody struct{ io.ReadCloser }
type bodyError struct{ error }

func (e *bodyError) Unwrap() error { return e.error }

func (body *remoteBody) Read(p []byte) (int, error) {
	n, err := body.ReadCloser.Read(p)
	if err != nil && err != io.EOF && transientTransport(err) {
		return n, &bodyError{err}
	}
	return n, err
}
