// Package httpx defines the gateway's common JSON responses.
package httpx

import (
	"encoding/json"
	"io"
	"net/http"
)

// JSON writes a JSON response with the given status.
func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// Error writes the public error envelope.
func Error(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// Unavailable tells the client a dataset may be available again soon.
func Unavailable(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", "10")
	Error(w, http.StatusServiceUnavailable, "unavailable", message)
}

// Decode reads one bounded JSON document into the given value.
func Decode(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil || decoder.Decode(new(any)) != io.EOF {
		Error(w, 400, "invalid_json", "Provide a valid JSON request body.")
		return false
	}
	return true
}
