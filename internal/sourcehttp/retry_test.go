package sourcehttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchRetriesTransientStatuses(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("request used %s, want HEAD", r.Method)
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusRequestTimeout)
		case 2:
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.Header().Set("Content-Length", "42")
		}
	}))
	defer server.Close()

	var log bytes.Buffer
	var delays []time.Duration
	req, err := http.NewRequestWithContext(WithRetryLog(t.Context(), &log), http.MethodHead, server.URL+"/extract", nil)
	if err != nil {
		t.Fatal(err)
	}
	size, err := fetch(server.Client(), req, func(res *http.Response) (int64, error) {
		return res.ContentLength, nil
	}, func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	})
	if err != nil || size != 42 || calls.Load() != 4 {
		t.Fatalf("size = %d, error = %v, requests = %d", size, err, calls.Load())
	}
	if len(delays) != 3 || delays[0] < 8*time.Second || delays[0] > 12*time.Second ||
		delays[1] != 30*time.Second || delays[2] < 32*time.Second || delays[2] > 48*time.Second {
		t.Fatalf("unexpected retry delays: %v", delays)
	}
	for i, status := range []int{408, 429, 502} {
		line := fmt.Sprintf("(attempt %d/5): HEAD %s/extract returned HTTP %d", i+2, req.URL.Host, status)
		if !strings.Contains(log.String(), line) {
			t.Errorf("expected %q in job log %q", line, log.String())
		}
	}
}

func TestFetchAttemptsAreBounded(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		wantCalls  int32
	}{
		{name: "server unavailable", status: 503, wantCalls: 5},
		{name: "forbidden", status: 403, wantCalls: 1},
		{name: "missing", status: 404, wantCalls: 1},
		{name: "wait budget", status: 429, retryAfter: "301", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fetch(server.Client(), req, readOK, withoutWaiting)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", tc.status)) || calls.Load() != tc.wantCalls {
				t.Fatalf("error = %v, requests = %d, want %d", err, calls.Load(), tc.wantCalls)
			}
		})
	}
}

func TestFetchRetriesHeaderTimeout(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Length", "42")
	}))
	defer server.Close()

	transport := server.Client().Transport.(*http.Transport)
	transport.ResponseHeaderTimeout = 200 * time.Millisecond
	var log bytes.Buffer
	req, err := http.NewRequestWithContext(WithRetryLog(t.Context(), &log), http.MethodHead, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	size, err := fetch(server.Client(), req, func(res *http.Response) (int64, error) {
		return res.ContentLength, nil
	}, withoutWaiting)
	if err != nil || size != 42 || calls.Load() != 2 {
		t.Fatalf("size = %d, error = %v, requests = %d", size, err, calls.Load())
	}
	if !strings.Contains(log.String(), "timeout awaiting response headers") {
		t.Errorf("job log = %q, want header timeout", log.String())
	}
}

func TestFetchRetriesInterruptedBody(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6")
		if calls.Add(1) == 1 {
			fmt.Fprint(w, "bad")
			return
		}
		fmt.Fprint(w, "hello!")
	}))
	defer server.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := fetch(server.Client(), req, readOK, withoutWaiting)
	if err != nil || string(result) != "hello!" || calls.Load() != 2 {
		t.Fatalf("result = %q, error = %v, requests = %d", result, err, calls.Load())
	}
}

func TestFetchCancellationInterruptsBackoff(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := fetch(server.Client(), req, readOK, func(ctx context.Context, delay time.Duration) error {
			close(waiting)
			return wait(ctx, delay)
		})
		done <- err
	}()
	select {
	case <-waiting:
		cancel()
	case err := <-done:
		t.Fatalf("fetch finished before retry: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("fetch did not schedule retry")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("error = %v, requests = %d", err, calls.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetch did not stop after cancellation")
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, time.December, 14, 11, 0, 0, 0, time.UTC)
	for header, delay := range map[string]time.Duration{
		"45": 45 * time.Second,
		now.Add(50 * time.Second).Format(http.TimeFormat): 50 * time.Second,
		now.Add(-time.Second).Format(http.TimeFormat):     0,
		"invalid":              0,
		"18446744073709551616": math.MaxInt64,
	} {
		if got := parseRetryAfter(header, now); got != delay {
			t.Errorf("Retry-After %q yielded %s, want %s", header, got, delay)
		}
	}
}

func readOK(res *http.Response) ([]byte, error) {
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return io.ReadAll(res.Body)
}

func withoutWaiting(context.Context, time.Duration) error { return nil }
