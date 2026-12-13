package helpers

import (
	"encoding/json"
	"io"
	"net/http"
)

// WriteJSONStatus answers with v as JSON, never cached.
func WriteJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteJSON answers OK with v as JSON.
func WriteJSON(w http.ResponseWriter, v any) { WriteJSONStatus(w, http.StatusOK, v) }

// MaxJSONBody is the most a JSON request may send. Bigger bodies (a batch of paths) say so where they're read.
const MaxJSONBody = 64 << 10

// ReadJSON reads a request's JSON body into v, at most MaxJSONBody of it; an HTTPError the asker can read if it
// can't be.
func ReadJSON(r *http.Request, v any) error {
	return ReadJSONUpTo(r, v, MaxJSONBody)
}

// ReadJSONUpTo is ReadJSON with its own limit.
func ReadJSONUpTo(r *http.Request, v any, limit int64) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v); err != nil {
		return HTTPError{Code: http.StatusBadRequest, Msg: "That request wasn't understood."}
	}
	return nil
}
