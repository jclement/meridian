// Routing handlers publish only a coordinate to request-scoped usage collection.
package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/jclement/meridian/internal/geo"
)

type originContext struct{}

// WithOriginCollector gives routing handlers a request-scoped usage callback.
func WithOriginCollector(r *http.Request, record func(geo.Point)) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), originContext{}, record))
}

func recordOrigin(r *http.Request, point geo.Point) {
	if record, ok := r.Context().Value(originContext{}).(func(geo.Point)); ok && point.Valid() {
		record(point)
	}
}

func recordNativeOrigin(r *http.Request) {
	if _, ok := r.Context().Value(originContext{}).(func(geo.Point)); !ok || r.PathValue("action") == "status" {
		return
	}
	body := []byte(r.URL.Query().Get("json"))
	if r.Method == "POST" && r.ContentLength != 0 {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	var request struct {
		Locations []geo.Point
		Sources   []geo.Point
		Shape     []geo.Point
		Encoded   string `json:"encoded_polyline"`
	}
	if json.Unmarshal(body, &request) != nil {
		return
	}
	for _, points := range [][]geo.Point{request.Locations, request.Sources, request.Shape} {
		if len(points) > 0 {
			recordOrigin(r, points[0])
			return
		}
	}
	if request.Encoded != "" {
		points, err := geo.DecodePolyline(request.Encoded, 6, 20000)
		if err == nil && len(points) > 0 {
			recordOrigin(r, points[0])
		}
	}
}
