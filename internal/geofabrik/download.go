// Downloads use conditional requests and keep old inputs usable until transport succeeds.
package geofabrik

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/jclement/meridian/internal/sourcehttp"
)

type Source struct {
	Path      string
	Digest    string
	Timestamp int64
	Bytes     int64
	Host      string
}

type validator struct {
	ETag     string
	Modified string
	Digest   string
	Bytes    int64
}

func sourceRequest(ctx context.Context, method, address, etag, modified string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
		return nil, fmt.Errorf("invalid HTTPS source URL")
	}
	req.Header.Set("User-Agent", "meridian/1 (OSM extract cache)")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	return req, nil
}

func (c *Client) extract(region Region) (string, *http.Client, error) {
	if mirror := c.Mirrors[region.Properties.ID]; mirror != "" {
		client := *c.HTTP
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("OSM mirror exceeded the redirect limit")
			}
			if req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
				return fmt.Errorf("OSM mirror redirected outside HTTPS or supplied credentials")
			}
			return nil
		}
		return mirror, &client, nil
	}
	address := region.Properties.URLs["pbf"]
	if !sourceURL(address) {
		return "", nil, fmt.Errorf("invalid extract URL")
	}
	return address, c.HTTP, nil
}

// Size asks the configured extract source for its current compressed download length.
func (c *Client) Size(ctx context.Context, region Region) (int64, error) {
	address, client, err := c.extract(region)
	if err != nil {
		return 0, err
	}
	req, err := sourceRequest(ctx, http.MethodHead, address, "", "")
	if err != nil {
		return 0, err
	}
	return sourcehttp.Fetch(client, req, func(res *http.Response) (int64, error) {
		if res.StatusCode != http.StatusOK || res.ContentLength <= 0 {
			return 0, fmt.Errorf("extract size unavailable for %s (HTTP %d)", region.Properties.ID, res.StatusCode)
		}
		return res.ContentLength, nil
	})
}

// Download atomically refreshes the cached PBF and returns its content fingerprint.
func (c *Client) Download(ctx context.Context, region Region, limit int64, progress func(done, total int64)) (Source, error) {
	address, client, err := c.extract(region)
	if err != nil {
		return Source{}, err
	}
	hash := sha256.Sum256([]byte(address))
	dir := filepath.Join(c.Dir, "sources", "osm")
	if err := os.MkdirAll(dir, 0750); err != nil {
		return Source{}, err
	}
	path := filepath.Join(dir, hex.EncodeToString(hash[:8])+".osm.pbf")
	var old validator
	raw, _ := os.ReadFile(path + ".json")
	_ = json.Unmarshal(raw, &old)
	if info, err := os.Stat(path); err != nil || info.Size() != old.Bytes || old.Digest == "" {
		old = validator{}
	}
	req, err := sourceRequest(ctx, http.MethodGet, address, old.ETag, old.Modified)
	if err != nil {
		return Source{}, err
	}
	fresh, err := sourcehttp.Fetch(client, req, func(res *http.Response) (validator, error) {
		if res.StatusCode == http.StatusNotModified && old.Digest != "" {
			return old, nil
		}
		if res.StatusCode != http.StatusOK {
			return validator{}, fmt.Errorf("HTTP %d", res.StatusCode)
		}
		return saveDownload(path, res, limit, progress)
	})
	if err != nil {
		return Source{}, fmt.Errorf("downloading %s: %w", region.Properties.ID, err)
	}
	return source(path, req.URL.Hostname(), fresh), nil
}

func source(path, host string, v validator) Source {
	modified, _ := http.ParseTime(v.Modified)
	stamp := modified.Unix()
	if modified.IsZero() {
		stamp = 0
	}
	return Source{Path: path, Digest: v.Digest, Timestamp: stamp, Bytes: v.Bytes, Host: host}
}

func saveDownload(path string, res *http.Response, limit int64, progress func(done, total int64)) (validator, error) {
	if res.ContentLength > limit {
		return validator{}, fmt.Errorf("extract grew beyond the reserved space")
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".extract-*")
	if err != nil {
		return validator{}, err
	}
	defer os.Remove(temp.Name())
	hash := sha256.New()
	var output io.Writer = io.MultiWriter(temp, hash)
	if progress != nil {
		total := max(0, res.ContentLength)
		progress(0, total)
		output = &downloadProgress{output: output, report: progress, total: total}
	}
	count, copyErr := io.Copy(output, io.LimitReader(res.Body, limit+1))
	closeErr := temp.Close()
	if copyErr != nil {
		return validator{}, copyErr
	}
	if closeErr != nil {
		return validator{}, closeErr
	}
	if count <= 0 || count > limit {
		return validator{}, fmt.Errorf("extract is empty or exceeds the reserved space")
	}
	fresh := validator{res.Header.Get("ETag"), res.Header.Get("Last-Modified"), hex.EncodeToString(hash.Sum(nil)), count}
	// A crash between renames can force a download, but cannot reuse a stale validator.
	if err := os.Remove(path + ".json"); err != nil && !os.IsNotExist(err) {
		return validator{}, err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return validator{}, err
	}
	raw, _ := json.Marshal(fresh)
	return fresh, writeAtomic(path+".json", raw)
}

func writeAtomic(path string, body []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".metadata-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(body)
	closeErr := temp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp.Name(), path)
}

type downloadProgress struct {
	output      io.Writer
	report      func(done, total int64)
	done, total int64
}

func (p *downloadProgress) Write(data []byte) (int, error) {
	n, err := p.output.Write(data)
	if n > 0 {
		p.done += int64(n)
		p.report(p.done, p.total)
	}
	return n, err
}
