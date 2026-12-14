// Package elevation converts public point, profile and lookup requests to Valhalla height.
package elevation

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/jclement/meridian/internal/routing"
	"github.com/jclement/meridian/internal/stats"
)

const maxPoints = 20000

type handler struct{ upstream *routing.Client }

type heightRequest struct {
	Shape    []geo.Point `json:"shape,omitempty"`
	Encoded  string      `json:"encoded_polyline,omitempty"`
	Range    bool        `json:"range,omitempty"`
	Resample float64     `json:"resample_distance,omitempty"`
}

type heightResponse struct {
	Shape       []geo.Point   `json:"shape"`
	Encoded     string        `json:"encoded_polyline"`
	Height      []*float64    `json:"height"`
	RangeHeight [][2]*float64 `json:"range_height"`
}

type openLocation struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type openResult struct {
	Latitude  float64  `json:"latitude"`
	Longitude float64  `json:"longitude"`
	Elevation *float64 `json:"elevation"`
}

// Register mounts meridian elevation and the Open-Elevation-compatible lookup.
func Register(mux *http.ServeMux, client *routing.Client, wrap func(http.HandlerFunc) http.HandlerFunc) {
	h := handler{upstream: client}
	mux.HandleFunc("GET /elevation/v1/point", wrap(h.point))
	mux.HandleFunc("POST /elevation/v1/profile", wrap(h.profile))
	mux.HandleFunc("GET /api/v1/lookup", wrap(h.lookup))
	mux.HandleFunc("POST /api/v1/lookup", wrap(h.lookup))
	mux.HandleFunc("OPTIONS /elevation/", wrap(http.NotFound))
	mux.HandleFunc("OPTIONS /api/v1/lookup", wrap(http.NotFound))
}

func (h handler) point(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	point, err := geo.ParsePoint(query.Get("lat"), query.Get("lon"))
	if err != nil {
		invalid(w, err.Error())
		return
	}
	res, ok := h.height(w, r, heightRequest{Shape: []geo.Point{point}})
	if !ok {
		return
	}
	if len(res.Height) != 1 {
		badResponse(w)
		return
	}
	if res.Height[0] == nil {
		httpx.Error(w, 404, "no_elevation", "Elevation is unavailable at this point.")
		return
	}
	stats.RecordElevationSamples(r, 1)
	httpx.JSON(w, 200, struct {
		geo.Point
		Elevation float64 `json:"elevation_m"`
	}{point, *res.Height[0]})
}

func (h handler) profile(w http.ResponseWriter, r *http.Request) {
	var profile struct {
		Points   [][]float64 `json:"points"`
		Polyline string      `json:"polyline6"`
		Resample float64     `json:"resample_m"`
	}
	if !httpx.Decode(w, r, &profile) {
		return
	}
	if (len(profile.Points) == 0) == (profile.Polyline == "") ||
		profile.Resample < 0 || math.IsNaN(profile.Resample) || math.IsInf(profile.Resample, 0) || len(profile.Points) > maxPoints {
		invalid(w, "Provide points or a polyline6 and a nonnegative resample_m.")
		return
	}
	input := heightRequest{Range: true, Encoded: profile.Polyline, Resample: profile.Resample}
	for _, pair := range profile.Points {
		if len(pair) != 2 {
			invalid(w, "Points must be [longitude, latitude] pairs.")
			return
		}
		point := geo.Point{Lon: pair[0], Lat: pair[1]}
		if !point.Valid() {
			invalid(w, "Invalid profile coordinate.")
			return
		}
		input.Shape = append(input.Shape, point)
	}
	count := len(input.Shape)
	if input.Encoded != "" {
		points, err := geo.DecodePolyline(input.Encoded, 6, maxPoints)
		if err != nil {
			invalid(w, err.Error())
			return
		}
		count = len(points)
	}
	if count < 2 {
		invalid(w, "A profile needs at least two points.")
		return
	}
	res, ok := h.height(w, r, input)
	if !ok {
		return
	}
	writeProfile(w, r, res)
}

func writeProfile(w http.ResponseWriter, r *http.Request, res heightResponse) {
	points := res.Shape
	if res.Encoded != "" {
		var err error
		points, err = geo.DecodePolyline(res.Encoded, 6, maxPoints)
		if err != nil {
			badResponse(w)
			return
		}
	}
	if len(points) == 0 || len(points) != len(res.RangeHeight) {
		badResponse(w)
		return
	}
	type sample struct {
		geo.Point
		Distance  float64  `json:"distance_m"`
		Elevation *float64 `json:"elevation_m"`
	}
	samples := make([]sample, 0, len(points))
	count := 0
	for i, point := range points {
		if res.RangeHeight[i][0] == nil || !point.Valid() {
			badResponse(w)
			return
		}
		height := res.RangeHeight[i][1]
		if height != nil {
			count++
		}
		samples = append(samples, sample{point, *res.RangeHeight[i][0], height})
	}
	stats.RecordElevationSamples(r, count)
	httpx.JSON(w, 200, map[string]any{"samples": samples})
}

func (h handler) lookup(w http.ResponseWriter, r *http.Request) {
	points, ok := lookupPoints(w, r)
	if !ok {
		return
	}
	res, ok := h.height(w, r, heightRequest{Shape: points})
	if !ok {
		return
	}
	if len(res.Height) != len(points) {
		badResponse(w)
		return
	}
	results := make([]openResult, 0, len(points))
	count := 0
	for i, point := range points {
		height := res.Height[i]
		if height == nil {
			// Open-Elevation returns zero where no sample is available.
			zero := 0.0
			height = &zero
		} else {
			count++
		}
		results = append(results, openResult{point.Lat, point.Lon, height})
	}
	stats.RecordElevationSamples(r, count)
	httpx.JSON(w, 200, map[string]any{"results": results})
}

func lookupPoints(w http.ResponseWriter, r *http.Request) ([]geo.Point, bool) {
	points := []geo.Point{}
	if r.Method == "GET" {
		for item := range strings.SplitSeq(r.URL.Query().Get("locations"), "|") {
			lat, lon, _ := strings.Cut(item, ",")
			point, err := geo.ParsePoint(lat, lon)
			if err != nil {
				invalid(w, err.Error())
				return nil, false
			}
			points = append(points, point)
			if len(points) > maxPoints {
				break
			}
		}
	} else {
		var input struct {
			Locations []openLocation `json:"locations"`
		}
		if !httpx.Decode(w, r, &input) {
			return nil, false
		}
		for _, item := range input.Locations {
			if item.Latitude == nil || item.Longitude == nil {
				invalid(w, "Each location needs latitude and longitude.")
				return nil, false
			}
			point := geo.Point{Lat: *item.Latitude, Lon: *item.Longitude}
			if !point.Valid() {
				invalid(w, "Invalid location coordinate.")
				return nil, false
			}
			points = append(points, point)
			if len(points) > maxPoints {
				break
			}
		}
	}
	if len(points) == 0 || len(points) > maxPoints {
		invalid(w, fmt.Sprintf("Provide 1 to %d locations.", maxPoints))
		return nil, false
	}
	return points, true
}

func (h handler) height(w http.ResponseWriter, r *http.Request, input heightRequest) (heightResponse, bool) {
	var response heightResponse
	res, err := h.upstream.Post(r.Context(), "height", input)
	if err != nil {
		httpx.Unavailable(w, "The elevation service is temporarily unavailable.")
		return response, false
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		invalid(w, "Valhalla could not sample these locations.")
		return response, false
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&response) != nil {
		badResponse(w)
		return response, false
	}
	return response, true
}

func invalid(w http.ResponseWriter, message string) { httpx.Error(w, 400, "invalid_request", message) }
func badResponse(w http.ResponseWriter) {
	httpx.Error(w, 502, "upstream_error", "Valhalla returned an invalid elevation response.")
}
