// Dashboard queries read chart-ready rollups and bounded z8 heat datasets.
package stats

import (
	"context"
	"database/sql"
	"math"
	"net/http"
	"time"

	"github.com/jclement/meridian/internal/httpx"
)

type row struct {
	Hour     int64  `json:"hour"`
	KeyID    int64  `json:"key_id"`
	Group    string `json:"group"`
	Status   int    `json:"status_class"`
	Requests int64  `json:"requests"`
	Bytes    int64  `json:"bytes"`
}
type countryCount struct {
	Country  string `json:"country"`
	Requests int64  `json:"requests"`
}
type heatPoint struct {
	Lon      float64 `json:"lon"`
	Lat      float64 `json:"lat"`
	Requests int64   `json:"requests"`
}
type dashboard struct {
	Usage     []row          `json:"usage"`
	Countries []countryCount `json:"countries"`
	Tiles     []heatPoint    `json:"tiles"`
	Routes    []heatPoint    `json:"routes"`
}

// Register mounts the authenticated dashboard data endpoint.
func (a *Aggregator) Register(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /admin/api/usage", wrap(func(w http.ResponseWriter, r *http.Request) {
		window := r.URL.Query().Get("window")
		if window == "" {
			window = "7d"
		}
		result, err := a.query(r.Context(), window, time.Now())
		if err != nil {
			httpx.Error(w, 500, "internal_error", "Could not read usage rollups.")
			return
		}
		httpx.JSON(w, 200, result)
	}))
}

func (a *Aggregator) query(ctx context.Context, window string, now time.Time) (dashboard, error) {
	var result dashboard
	hours, days := bounds(window, now.Unix())
	var err error
	result.Usage, err = collect(ctx, a.reader, `SELECT CASE WHEN ? THEN hour ELSE hour/86400*86400 END,ifnull(key_id,0),grp,status_class,sum(requests),sum(bytes)
		FROM usage_hourly WHERE hour>=? GROUP BY 1,2,3,4 ORDER BY 1`, []any{window == "24h", hours},
		func(rows *sql.Rows, item *row) error {
			return rows.Scan(&item.Hour, &item.KeyID, &item.Group, &item.Status, &item.Requests, &item.Bytes)
		})
	if err != nil {
		return result, err
	}
	query, args := `SELECT country,sum(requests) FROM origin_country_daily WHERE day>=? GROUP BY country ORDER BY 2 DESC`, []any{days}
	if window == "24h" {
		query, args = `SELECT country,sum(requests) FROM usage_hourly WHERE hour>=? GROUP BY country ORDER BY 2 DESC`, []any{hours}
	}
	result.Countries, err = collect(ctx, a.reader, query, args, func(rows *sql.Rows, item *countryCount) error { return rows.Scan(&item.Country, &item.Requests) })
	if err != nil {
		return result, err
	}
	result.Tiles, err = a.heat(ctx, window, "tiles", hours, days)
	if err != nil {
		return result, err
	}
	result.Routes, err = a.heat(ctx, window, "routes", hours, days)
	return result, err
}

func bounds(window string, now int64) (int64, int64) {
	today := now / daySeconds * daySeconds
	switch window {
	case "24h":
		return now/hourSeconds*hourSeconds - 23*hourSeconds, today - daySeconds
	case "30d":
		return today - 29*daySeconds, today - 29*daySeconds
	case "all":
		return 0, 0
	default:
		return today - 6*daySeconds, today - 6*daySeconds
	}
}

func (a *Aggregator) heat(ctx context.Context, window, layer string, hours, days int64) ([]heatPoint, error) {
	table := "tile_heat"
	if layer == "routes" {
		table = "route_heat"
	}
	query, args := `SELECT z8_x,z8_y,sum(requests) FROM `+table+` WHERE day>=? GROUP BY 1,2`, []any{days}
	if window == "24h" {
		query, args = `SELECT z8_x,z8_y,sum(requests) FROM heat_hourly WHERE hour>=? AND layer=? GROUP BY 1,2`, []any{hours, layer}
	}
	return collect(ctx, a.reader, query, args, func(rows *sql.Rows, item *heatPoint) error {
		var x, y int
		if err := rows.Scan(&x, &y, &item.Requests); err != nil {
			return err
		}
		const width = 1 << heatZoom
		item.Lon = (float64(x)+.5)*360/width - 180
		item.Lat = math.Atan(math.Sinh(math.Pi*(1-2*(float64(y)+.5)/width))) * 180 / math.Pi
		return nil
	})
}

func collect[T any](ctx context.Context, db *sql.DB, query string, args []any, scan func(*sql.Rows, *T) error) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := []T{}
	for rows.Next() {
		var result T
		if err := scan(rows, &result); err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}
