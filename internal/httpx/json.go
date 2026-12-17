package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
)

// MaxJSONBodyBytes is the maximum accepted request body size for JSON endpoints.
const MaxJSONBodyBytes = 1 << 20

// HTTPError describes a client-facing error that maps to the API error envelope.
type HTTPError struct {
	Status  int
	Code    string
	Message string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
}

// DecodeJSON strictly decodes a JSON request body into dst.
//
// It requires an application/json Content-Type, caps the body at
// MaxJSONBodyBytes, rejects unknown fields, and requires exactly one JSON value.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) *HTTPError {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &HTTPError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Content-Type must be application/json",
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		return decodeError(err, "Invalid JSON body")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err != nil {
			return decodeError(err, "Request body must contain a single JSON value")
		}
		return &HTTPError{
			Status:  http.StatusBadRequest,
			Code:    CodeValidationError,
			Message: "Request body must contain a single JSON value",
		}
	}
	return nil
}

func decodeError(err error, message string) *HTTPError {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return &HTTPError{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    CodePayloadTooLarge,
			Message: "Request body too large",
		}
	}
	return &HTTPError{
		Status:  http.StatusBadRequest,
		Code:    CodeValidationError,
		Message: message,
	}
}
