package helpers

import (
	"errors"
	"io/fs"
	"log"
	"net/http"
)

// HTTPError is an answer for the person asking: the status, and words they can act on.
type HTTPError struct {
	Code int
	Msg  string
}

func (e HTTPError) Error() string { return e.Msg }

// WriteError answers a request that failed: an HTTPError as it says, something gone as "no longer exists", and
// anything else as a fault on the NAS, its details kept in the log rather than the answer.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var he HTTPError
	switch {
	case errors.As(err, &he):
		WriteJSONStatus(w, he.Code, map[string]string{"error": he.Msg})
	case errors.Is(err, fs.ErrNotExist):
		WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "That item no longer exists."})
	default:
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
		WriteJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong on the NAS."})
	}
}
