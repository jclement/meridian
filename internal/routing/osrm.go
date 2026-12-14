// The OSRM adapter translates URL options into Valhalla's OSRM serializer.
package routing

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jclement/meridian/internal/geo"
)

type osrmRequest struct {
	Locations  []geo.Point `json:"locations"`
	Costing    string      `json:"costing"`
	Format     string      `json:"format"`
	Directions string      `json:"directions_type"`
	Alternates int         `json:"alternates"`
	Shape      string      `json:"shape_format"`
}

func translate(profile, coords string, query url.Values) (osrmRequest, string, error) {
	costing := map[string]string{"driving": "auto", "car": "auto", "cycling": "bicycle", "bike": "bicycle", "walking": "pedestrian", "foot": "pedestrian"}[profile]
	if costing == "" {
		return osrmRequest{}, "", fmt.Errorf("unsupported routing profile")
	}
	locations, err := parseLocations(coords)
	if err != nil {
		return osrmRequest{}, "", err
	}
	request := osrmRequest{Locations: locations, Costing: costing, Format: "osrm", Directions: "none", Shape: "polyline5"}
	switch query.Get("steps") {
	case "true":
		request.Directions = "instructions"
	case "false", "":
	default:
		return request, "", fmt.Errorf("steps must be true or false")
	}
	switch query.Get("geometries") {
	case "polyline6", "geojson":
		request.Shape = query.Get("geometries")
	case "polyline", "":
	default:
		return request, "", fmt.Errorf("unsupported geometries format")
	}
	overview := query.Get("overview")
	switch overview {
	case "", "simplified", "full", "false":
	default:
		return request, "", fmt.Errorf("overview must be simplified, full or false")
	}
	request.Alternates, err = alternates(query.Get("alternatives"))
	return request, overview, err
}

func alternates(value string) (int, error) {
	switch value {
	case "false", "":
		return 0, nil
	case "true":
		return 1, nil
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 0 || count > 3 {
		return 0, fmt.Errorf("alternatives must be true, false or an integer from 0 to 3")
	}
	return count, nil
}

func parseLocations(coords string) ([]geo.Point, error) {
	count := strings.Count(coords, ";") + 1
	if count < 2 || count > MaxLocations {
		return nil, fmt.Errorf("provide 2 to %d coordinates", MaxLocations)
	}
	locations := make([]geo.Point, 0, count)
	var distance float64
	for coord := range strings.SplitSeq(coords, ";") {
		lon, lat, _ := strings.Cut(coord, ",")
		point, err := geo.ParsePoint(lat, lon)
		if err != nil {
			return nil, err
		}
		if len(locations) > 0 {
			distance += geo.Distance(locations[len(locations)-1], point)
		}
		locations = append(locations, point)
	}
	if distance > MaxRouteMeters {
		return nil, fmt.Errorf("route exceeds the maximum supported distance")
	}
	return locations, nil
}

func (c *Client) osrm(w http.ResponseWriter, r *http.Request) {
	input, overview, err := translate(r.PathValue("profile"), r.PathValue("coords"), r.URL.Query())
	if err != nil {
		osrmError(w, 400, "InvalidOptions", err.Error())
		return
	}
	recordOrigin(r, input.Locations[0])
	result, err := c.Post(r.Context(), "route", input)
	if err != nil {
		w.Header().Set("Retry-After", "10")
		osrmError(w, 503, "ServiceUnavailable", "Valhalla is temporarily unavailable.")
		return
	}
	defer result.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	if result.StatusCode != 200 || overview == "full" {
		w.WriteHeader(result.StatusCode)
		_, _ = io.Copy(w, result.Body)
		return
	}
	adaptOverview(w, result.Body, overview, input.Shape)
}

func osrmError(w http.ResponseWriter, status int, code, message string) {
	httpxJSON(w, status, map[string]string{"code": code, "message": message})
}

func httpxJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func adaptOverview(w http.ResponseWriter, body io.Reader, overview, format string) {
	var result map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(body, 32<<20)).Decode(&result); err != nil {
		osrmError(w, 502, "ServiceUnavailable", "Valhalla returned an invalid response.")
		return
	}
	var routes []map[string]json.RawMessage
	if json.Unmarshal(result["routes"], &routes) == nil {
		for _, route := range routes {
			if overview == "false" {
				delete(route, "geometry")
			} else {
				simplifyGeometry(route, format)
			}
		}
		result["routes"], _ = json.Marshal(routes)
	}
	httpxJSON(w, 200, result)
}
