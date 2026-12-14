// Stats middleware observes the billed request at the public group boundary.
package stats

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/routing"
)

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *recorder) WriteHeader(status int) {
	if status >= 200 && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recorder) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	count, err := w.ResponseWriter.Write(body)
	w.bytes += int64(count)
	return count, err
}

// Unwrap allows HTTP's ResponseController to reach the original writer.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Observe records outcome, bytes, and the spatial cell when the endpoint has one.
func (a *Aggregator) Observe(group string, trust bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "OPTIONS" {
			next(w, r)
			return
		}
		rec := &recorder{ResponseWriter: w}
		entry := event{Group: group, Country: "XX"}
		if trust {
			entry.Country = country(r.Header.Get("CF-IPCountry"))
		}
		r = auth.WithKeyCollector(r, func(id int64) { entry.KeyID = id })
		if group == "routing" {
			r = routing.WithOriginCollector(r, func(point geo.Point) { entry.Cell = pointCell(point); entry.Layer = "routes" })
		}
		if group == "tiles" {
			entry.Cell, entry.Layer = requestTile(r)
		}
		next(rec, r)
		entry.Status, entry.Bytes = rec.status, rec.bytes
		if entry.Status == 0 {
			entry.Status = 200
		}
		a.add(time.Now(), entry)
	}
}

func country(value string) string {
	value = strings.ToUpper(value)
	if len(value) == 2 && value[0] >= 'A' && value[0] <= 'Z' && value[1] >= 'A' && value[1] <= 'Z' {
		return value
	}
	return "XX"
}

func requestTile(r *http.Request) (cell, string) {
	if r.PathValue("set") == "" {
		return cell{}, ""
	}
	yPart, _, _ := strings.Cut(r.PathValue("file"), ".")
	z, e1 := strconv.Atoi(r.PathValue("z"))
	x, e2 := strconv.Atoi(r.PathValue("x"))
	y, e3 := strconv.Atoi(yPart)
	if e1 != nil || e2 != nil || e3 != nil || z < 0 || z > 26 || x < 0 || x >= 1<<z || y < 0 || y >= 1<<z {
		return cell{}, ""
	}
	return tileCell(z, x, y), "tiles"
}
