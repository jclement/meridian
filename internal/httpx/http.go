// Package httpx defines the gateway's common JSON responses.
package httpx

import (
	"encoding/json"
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
