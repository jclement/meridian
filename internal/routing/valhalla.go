// Package routing passes allowed requests to the configured private Valhalla service.
package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/jclement/meridian/internal/httpx"
)

const (
	MaxLocations      = 100
	MaxRouteMeters    = 5_000_000
	MaxContours       = 4
	MaxContourMinutes = 120
	MaxMatrixPairs    = 400
	maxRequestBytes   = 2 << 20
)

type Client struct {
	upstream *url.URL
	http     *http.Client
	proxy    *httputil.ReverseProxy
}

var actions = map[string]bool{
	"route": true, "optimized_route": true, "sources_to_targets": true, "isochrone": true,
	"trace_route": true, "trace_attributes": true, "locate": true, "height": true, "status": true,
}

// New configures the private Valhalla client and streaming reverse proxy.
func New(upstream *url.URL) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 45 * time.Second
	client := &Client{
		upstream: upstream,
		http:     &http.Client{Timeout: 45 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	client.proxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Path = "/" + req.In.PathValue("action")
			req.Out.URL.RawPath = ""
			req.SetURL(upstream)
			req.Out.URL.RawQuery = stripKey(req.In.URL.RawQuery)
			req.Out.Header.Del("Authorization")
			req.Out.Header.Del("X-API-Key")
			req.Out.Header.Del("Cookie")
			req.Out.Header.Del("Referer")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			httpx.Unavailable(w, "Valhalla is loading or temporarily unavailable.")
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("Set-Cookie")
			res.Header.Del("Access-Control-Allow-Origin")
			if unavailable(res.StatusCode) {
				return fmt.Errorf("Valhalla returned %d", res.StatusCode)
			}
			return nil
		},
	}
	return client
}

func stripKey(query string) string {
	var kept []string
	for part := range strings.SplitSeq(query, "&") {
		name, _, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(name)
		if err == nil && decoded == "key" {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

func unavailable(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// Register mounts the native and OSRM-compatible public endpoints.
func (c *Client) Register(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /valhalla/{action}", wrap(c.native))
	mux.HandleFunc("POST /valhalla/{action}", wrap(c.native))
	mux.HandleFunc("OPTIONS /valhalla/", wrap(http.NotFound))
	mux.HandleFunc("GET /osrm/route/v1/{profile}/{coords}", wrap(c.osrm))
	mux.HandleFunc("OPTIONS /osrm/", wrap(http.NotFound))
}

func (c *Client) native(w http.ResponseWriter, r *http.Request) {
	if !actions[r.PathValue("action")] {
		httpx.Error(w, 404, "not_found", "Unsupported Valhalla action.")
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		if err != nil {
			httpx.Error(w, 413, "request_too_large", "Valhalla request exceeds the body limit.")
			return
		}
	}
	switch r.PathValue("action") {
	case "status":
		var err error
		body, err = publicStatus(r, body)
		if err != nil {
			httpx.Error(w, 400, "invalid_request", "Provide a valid Valhalla status request.")
			return
		}
	case "sources_to_targets":
		if matrixTooLarge(r, body) {
			httpx.Error(w, 400, "matrix_limit", "The routing matrix is limited to 400 source/target pairs.")
			return
		}
	}
	if r.Method == http.MethodPost {
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	recordNativeOrigin(r)
	c.proxy.ServeHTTP(w, r)
}

// Valhalla accepts JSON from either the query string or request body.
func publicStatus(r *http.Request, body []byte) ([]byte, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	query.Del("verbose")
	if raw := query.Get("json"); raw != "" {
		clean, err := stripVerbose([]byte(raw))
		if err != nil {
			return nil, err
		}
		query.Set("json", string(clean))
	}
	r.URL.RawQuery = query.Encode()
	return stripVerbose(body)
}

func stripVerbose(body []byte) ([]byte, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return body, nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(body, &options); err != nil {
		return nil, err
	}
	if _, found := options["verbose"]; !found {
		return body, nil
	}
	delete(options, "verbose")
	return json.Marshal(options)
}

func matrixTooLarge(r *http.Request, body []byte) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte(r.URL.Query().Get("json"))
	}
	var input struct {
		Sources []json.RawMessage `json:"sources"`
		Targets []json.RawMessage `json:"targets"`
	}
	if json.Unmarshal(body, &input) != nil || len(input.Targets) == 0 {
		return false
	}
	return len(input.Sources) > MaxMatrixPairs/len(input.Targets)
}

type Status struct {
	Reachable bool   `json:"reachable"`
	Version   string `json:"version,omitempty"`
}

// Healthy reports whether the private service answers its status endpoint.
func (c *Client) Healthy(ctx context.Context) bool { return c.Status(ctx).Reachable }

// Status requests Valhalla's service status with a short independent timeout.
func (c *Client) Status(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.upstream.JoinPath("status").String(), nil)
	if err != nil {
		return Status{}
	}
	res, err := c.http.Do(req)
	if err != nil {
		return Status{}
	}
	defer res.Body.Close()
	var status Status
	status.Reachable = res.StatusCode == 200
	if status.Reachable {
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&status)
		status.Reachable = true
	}
	return status
}

// Post sends an internal JSON action to Valhalla. The caller closes the response body.
func (c *Client) Post(ctx context.Context, action string, input any) (*http.Response, error) {
	if !actions[action] {
		return nil, fmt.Errorf("unsupported Valhalla action %q", action)
	}
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.upstream.JoinPath(action).String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if unavailable(res.StatusCode) {
		res.Body.Close()
		return nil, fmt.Errorf("Valhalla %s returned %d", action, res.StatusCode)
	}
	return res, nil
}
