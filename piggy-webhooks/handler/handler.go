package handler

import (
	"errors"
	"io"
	"net/http"
)

const (
	JSONContentType = `application/json`
	// MaxAdmitBodyBytes is above the kube-apiserver 3 MiB request body limit plus AdmissionReview overhead
	MaxAdmitBodyBytes = 8 << 20
	// MaxSecretBodyBytes is above the piggy-env payload size; the token is sent in a header
	MaxSecretBodyBytes = 64 << 10
)

// readBody reads at most limit bytes and returns the status code to use on failure
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, int, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, http.StatusRequestEntityTooLarge, err
		}
		return nil, http.StatusBadRequest, err
	}
	return body, http.StatusOK, nil
}
