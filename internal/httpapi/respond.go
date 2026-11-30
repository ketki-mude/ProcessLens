package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
)

// apiError is an error with an HTTP status code and a message that is
// safe to show to clients.
type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return e.message }

// errorf builds an *apiError with a formatted message.
func errorf(status int, format string, args ...any) error {
	return &apiError{status: status, message: fmt.Sprintf(format, args...)}
}

// errorResponse is the JSON body of every error reply.
type errorResponse struct {
	Error string `json:"error"`
}

// handle adapts a handler that returns an error into an http.HandlerFunc.
// An *apiError becomes a JSON reply with its status and message. Any other
// error means a bug or an outage: it is logged, and the client gets a
// generic 500 so internal details never leak.
func (s *Server) handle(h func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}

		var apiErr *apiError
		if errors.As(err, &apiErr) {
			s.writeJSON(w, apiErr.status, errorResponse{Error: apiErr.message})
			return
		}

		s.logger.ErrorContext(r.Context(), "request failed",
			"method", r.Method, "path", r.URL.Path, "err", err)
		s.writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal server error"})
	}
}

// writeJSON sends v as a JSON response with the given status code.
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// The status line is already sent, so the client can't be told. Log it.
		s.logger.Error("writing json response", "err", err)
	}
}

// decodeJSON reads exactly one JSON value from the request body into dst.
// It rejects a wrong Content-Type, unknown fields, trailing data and
// bodies over maxBytes, returning an *apiError that says what was wrong.
func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	if err := requireContentType(r, "application/json"); err != nil {
		return err
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		if tooLarge := tooLargeError(err); tooLarge != nil {
			return tooLarge
		}
		return errorf(http.StatusBadRequest, "invalid JSON: %v", err)
	}
	// A second Decode must reach the end of the body; anything else is extra data.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errorf(http.StatusBadRequest, "request body must contain a single JSON object")
	}
	return nil
}

// tooLargeError returns a 413 *apiError if err came from
// http.MaxBytesReader, and nil otherwise.
func tooLargeError(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return errorf(http.StatusRequestEntityTooLarge, "request body is larger than %d bytes", tooBig.Limit)
	}
	return nil
}

// requireContentType checks the request's media type, ignoring parameters
// such as "; charset=utf-8".
func requireContentType(r *http.Request, want string) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != want {
		return errorf(http.StatusUnsupportedMediaType, "Content-Type must be %s", want)
	}
	return nil
}

// pathID parses the {id} path value as a positive integer.
func pathID(r *http.Request) (int64, error) {
	return pathInt(r, "id")
}

// pathInt parses a named path value as a positive integer.
func pathInt(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		return 0, errorf(http.StatusBadRequest, "%s must be a positive integer, got %q", name, raw)
	}
	return id, nil
}
