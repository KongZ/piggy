package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/KongZ/piggy/piggy-webhooks/service"
	"github.com/rs/zerolog/log"
)

type getSecretFunc func(*service.GetSecretPayload) (*service.SanitizedEnv, service.Info, error)

// errCouldNotGetSecret is returned to the client; the cause is logged only.
var errCouldNotGetSecret = errors.New("could not get secret")

// secretError keeps the logged cause separate from the client message
type secretError struct {
	cause error
}

func (e *secretError) Error() string { return fmt.Sprintf("%s: %v", errCouldNotGetSecret, e.cause) }

func doServeSecretFunc(w http.ResponseWriter, r *http.Request, secretFunc getSecretFunc) ([]byte, service.Info, error) {
	// Step 1: Request validation. Only handle POST requests with a body and json content type.
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return nil, service.Info{}, fmt.Errorf("invalid method %s, only POST requests are allowed", r.Method)
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxSecretBodyBytes)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return nil, service.Info{}, fmt.Errorf("only 'application/x-www-form-urlencoded' is supported")
	}

	body, status, err := readBody(w, r, MaxSecretBodyBytes)
	if err != nil {
		w.WriteHeader(status)
		return nil, service.Info{}, fmt.Errorf("could not read request body: %v", err)
	}

	if contentType := r.Header.Get("Content-Type"); contentType != JSONContentType {
		w.WriteHeader(http.StatusBadRequest)
		return nil, service.Info{}, fmt.Errorf("unsupported content type %s, only %s is supported", contentType, JSONContentType)
	}

	serviceToken := r.Header.Get("X-Token")
	if len(serviceToken) == 0 {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, service.Info{}, fmt.Errorf("token is not supplied: %v", err)
	}

	// Step 2: Parse the request.
	var payload service.GetSecretPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return nil, service.Info{}, fmt.Errorf("could not deserialize request: %v", err)
	} else if payload.Name == "" {
		w.WriteHeader(http.StatusBadRequest)
		return nil, service.Info{}, fmt.Errorf("malformed payload: request is nil")
	}
	payload.Token = serviceToken
	// Serve request
	env, info, err := secretFunc(&payload)
	if err != nil {
		if errors.Is(err, service.ErrorAuthorized) {
			w.WriteHeader(http.StatusForbidden)
			return nil, info, err
		}
		w.WriteHeader(http.StatusBadRequest)
		return nil, info, &secretError{cause: err}
	}

	// Return the secrets with a response as JSON.
	bytes, err := json.Marshal(&env)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return nil, info, fmt.Errorf("marshaling response: %v", err)
	}
	return bytes, info, nil
}

// SecretHandler retreive and return secret from secret manager
func SecretHandler(secret getSecretFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// dump, err := httputil.DumpRequest(r, true)
		// if err != nil {
		// 	log.Error().Msgf("%v", err)
		// 	return
		// }
		// log.Info().Msgf("%q", dump)
		log.Debug().Msgf("Handling secret request ...")

		var writeErr error
		if bytes, info, err := doServeSecretFunc(w, r, secret); err == nil {
			log.Info().Str("namespace", info.Namespace).Str("pod_name", info.Name).Str("service_account", info.ServiceAccount).Str("secret_name", info.SecretName).Msgf("Request from [sa=%s], [pod=%s] was successful", info.ServiceAccount, info.Name)
			_, writeErr = w.Write(bytes)
		} else {
			log.Error().Str("namespace", info.Namespace).Str("pod_name", info.Name).Str("service_account", info.ServiceAccount).Str("secret_name", info.SecretName).Msgf("Request from [sa=%s], [pod=%s] was error: %v", info.ServiceAccount, info.Name, err)
			clientErr := err
			var secretErr *secretError
			if errors.As(err, &secretErr) {
				clientErr = errCouldNotGetSecret
			}
			_, writeErr = w.Write([]byte(clientErr.Error()))
		}
		if writeErr != nil {
			log.Error().Msgf("Could not write response: %v", writeErr)
		}
	})
}
