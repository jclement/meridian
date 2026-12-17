package geocode

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/jclement/meridian/internal/stats"
)

type Client struct {
	root       string
	mu         sync.RWMutex
	next       time.Time
	generation string
	active     *sql.DB
}

func New(root string) *Client { return &Client{root: filepath.Join(root, "geocode")} }

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		c.active.Close()
		c.active = nil
	}
	c.generation = ""
}

func (c *Client) Loaded() string {
	c.refresh()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.generation
}

func validateDB(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != 1 {
		return fmt.Errorf("unsupported geocode version %d", version)
	}
	var name string
	return db.QueryRowContext(ctx, "SELECT name FROM features LIMIT 1").Scan(&name)
}

func (c *Client) refresh() {
	c.mu.RLock()
	due := time.Now().After(c.next)
	c.mu.RUnlock()
	if !due {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.next) {
		return
	}
	c.next = time.Now().Add(10 * time.Second)
	target, err := os.Readlink(filepath.Join(c.root, "current"))
	if os.IsNotExist(err) {
		if c.active != nil {
			c.active.Close()
			c.active = nil
		}
		c.generation = ""
		return
	}
	if err != nil || target != filepath.Base(target) || target == "." || target == ".." || target == c.generation {
		return
	}
	db, err := openDB(filepath.Join(c.root, target, Filename), true)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err = validateDB(ctx, db)
		cancel()
	}
	if err != nil {
		if db != nil {
			db.Close()
		}
		slog.Warn("opening geocode generation", "generation", target, "error", err)
		return
	}
	if c.active != nil {
		c.active.Close()
	}
	c.active, c.generation = db, target
}

// Register mounts Photon-shaped search and reverse under the supplied prefix.
func (c *Client) Register(mux *http.ServeMux, prefix string, wrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET "+prefix+"/geocode/v1/search", wrap(c.handle(false)))
	mux.HandleFunc("GET "+prefix+"/geocode/v1/reverse", wrap(c.handle(true)))
	mux.HandleFunc("OPTIONS "+prefix+"/geocode/", wrap(http.NotFound))
}

func (c *Client) handle(isReverse bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		var query func(context.Context, *sql.DB) ([]Feature, error)
		if isReverse {
			options, err := parseReverse(values)
			if err != nil {
				httpx.Error(w, 400, "invalid_query", err.Error())
				return
			}
			query = func(ctx context.Context, db *sql.DB) ([]Feature, error) { return reverse(ctx, db, options) }
		} else {
			options, err := parseSearch(values)
			if err != nil {
				httpx.Error(w, 400, "invalid_query", err.Error())
				return
			}
			query = func(ctx context.Context, db *sql.DB) ([]Feature, error) { return search(ctx, db, options) }
		}
		c.refresh()
		c.mu.RLock()
		if c.active == nil {
			c.mu.RUnlock()
			w.Header().Set("Retry-After", "10")
			httpx.Error(w, 503, "no_data", "Geocoding data is loading.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		result, err := query(ctx, c.active)
		c.mu.RUnlock()
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("querying geocode generation", "error", err)
			}
			httpx.Unavailable(w, "Geocoding is temporarily unavailable.")
			return
		}
		stats.RecordGeocodeResults(r, len(result))
		httpx.JSON(w, http.StatusOK, Collection{"FeatureCollection", result})
	}
}

func parseSearch(values url.Values) (searchOptions, error) {
	var out searchOptions
	raw := strings.TrimSpace(values.Get("q"))
	if len(raw) == 0 || len(raw) > 160 || !utf8.ValidString(raw) {
		return out, errors.New("q must contain 1 to 160 UTF-8 bytes")
	}
	original := tokens(raw)
	out.query = normal(raw)
	out.single = utf8.RuneCountInString(strings.Join(original, "")) < 2
	if len(original) == 0 || len(original) > 12 {
		return out, errors.New("q must contain 1 to 12 words")
	}
	var err error
	if values.Has("lat") || values.Has("lon") {
		point, err := geo.ParsePoint(values.Get("lat"), values.Get("lon"))
		if err != nil {
			return out, err
		}
		out.near = &point
	}
	if out.single && out.near == nil {
		return out, errors.New("a one-character query requires lat and lon")
	}
	if values.Has("bbox") {
		parts := strings.Split(values.Get("bbox"), ",")
		if len(parts) != 4 {
			return out, errors.New("bbox must be minLon,minLat,maxLon,maxLat")
		}
		west, err := geo.ParsePoint(parts[1], parts[0])
		east, eastErr := geo.ParsePoint(parts[3], parts[2])
		if err != nil || eastErr != nil || west.Lon > east.Lon || west.Lat > east.Lat {
			return out, errors.New("invalid bbox coordinates or order")
		}
		out.box = &bounds{west.Lon, west.Lat, east.Lon, east.Lat}
	}
	out.prefix = original[len(original)-1]
	out.layers, out.limit, err = parseLayersAndLimit(values, 10, 50)
	return out, err
}

func parseReverse(values url.Values) (reverseOptions, error) {
	point, err := geo.ParsePoint(values.Get("lat"), values.Get("lon"))
	if err != nil {
		return reverseOptions{}, err
	}
	out := reverseOptions{point: point, radius: 250}
	if values.Has("radius_m") {
		out.radius, err = strconv.ParseFloat(values.Get("radius_m"), 64)
		if err != nil || out.radius <= 0 || out.radius > 5000 || math.IsNaN(out.radius) {
			return out, errors.New("radius_m must be greater than 0 and at most 5000")
		}
	}
	out.layers, out.limit, err = parseLayersAndLimit(values, 1, 20)
	return out, err
}

func parseLayersAndLimit(values url.Values, defaultLimit, maxLimit int) ([]string, int, error) {
	var layers []string
	for _, list := range values["layer"] {
		for value := range strings.SplitSeq(list, ",") {
			value = strings.TrimSpace(value)
			switch value {
			case "place", "poi", "street", "address", "admin":
				if !slices.Contains(layers, value) {
					layers = append(layers, value)
				}
			default:
				return nil, 0, errors.New("layer must be place, poi, street, address or admin")
			}
		}
	}
	if !values.Has("limit") {
		return layers, defaultLimit, nil
	}
	limit, err := strconv.Atoi(values.Get("limit"))
	if err != nil || limit < 1 || limit > maxLimit {
		return nil, 0, fmt.Errorf("limit must be between 1 and %d", maxLimit)
	}
	return layers, limit, nil
}
