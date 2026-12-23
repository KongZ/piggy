package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestSanitizeEnv_Append verifies that normal environment variables are appended
// while Piggy-specific ones are filtered out.
func TestSanitizeEnv_Append(t *testing.T) {
	env := &sanitizedEnv{Env: []string{}}

	// Should append normal env
	env.append("MY_VAR", "my-value")
	assert.Contains(t, env.Env, "MY_VAR=my-value")

	// Should NOT append piggy env
	env.append("PIGGY_AWS_REGION", "us-east-1")
	assert.NotContains(t, env.Env, "PIGGY_AWS_REGION=us-east-1")
}

// TestDoSanitize checks the core logic of replacing Piggy secret references with actual values.
func TestDoSanitize(t *testing.T) {
	references := map[string]string{
		"DB_PASS": "piggy:db-pass",
		"API_KEY": "piggy:api-key",
		"NORMAL":  "value",
	}
	env := &sanitizedEnv{Env: []string{}}
	secrets := map[string]string{
		"db-pass": "secret123",
		"api-key": "key456",
	}

	doSanitize(references, env, secrets)

	assert.Contains(t, env.Env, "DB_PASS=secret123")
	assert.Contains(t, env.Env, "API_KEY=key456")
	assert.Contains(t, env.Env, "NORMAL=value")
}

// TestAwsErr ensures that a nil error returns false for being an AWS API error.
func TestAwsErr(t *testing.T) {
	assert.False(t, awsErr(nil))
	// We can't easily mock smithy.APIError without more imports, but nil case is fine
}

func TestProxyRejectsUnsafeConfiguration(t *testing.T) {
	t.Setenv("PIGGY_ADDRESS", "http://proxy")
	assert.ErrorContains(t, requestSecrets(nil, nil, nil), "HTTPS")
	t.Setenv("PIGGY_ADDRESS", "https://proxy")
	t.Setenv("PIGGY_SKIP_VERIFY_TLS", "false")
	t.Setenv("PIGGY_CA_CERT", "invalid")
	assert.ErrorContains(t, requestSecrets(nil, nil, nil), "PIGGY_CA_CERT")
}

// TestInstallPermissions verifies the installed binary is executable but not writable by other users.
func TestInstallPermissions(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	assert.NoError(t, os.WriteFile(src, []byte("bin"), 0600))
	dst := t.TempDir()
	assert.NoError(t, install(src, dst))
	info, err := os.Stat(filepath.Join(dst, "piggy-env"))
	assert.NoError(t, err)
	assert.Equal(t, os.FileMode(0755), info.Mode().Perm())
}

// TestReadServiceToken verifies the piggy token is preferred and the legacy token is the fallback.
func TestReadServiceToken(t *testing.T) {
	dir := t.TempDir()
	piggy := filepath.Join(dir, "piggy")
	legacy := filepath.Join(dir, "legacy")
	assert.NoError(t, os.WriteFile(legacy, []byte("legacy-token"), 0600))

	token, err := readServiceToken([]string{piggy, legacy})
	assert.NoError(t, err)
	assert.Equal(t, "legacy-token", token)

	assert.NoError(t, os.WriteFile(piggy, []byte("piggy-token"), 0600))
	token, err = readServiceToken([]string{piggy, legacy})
	assert.NoError(t, err)
	assert.Equal(t, "piggy-token", token)

	_, err = readServiceToken([]string{filepath.Join(dir, "missing")})
	assert.ErrorContains(t, err, "no token found")
}

// TestRequestSecretsTimeout verifies a proxy that never answers does not block piggy-env.
func TestRequestSecretsTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer server.Close()
	defer close(release)

	token := filepath.Join(t.TempDir(), "token")
	assert.NoError(t, os.WriteFile(token, []byte("token"), 0600))
	oldPaths, oldTimeout := tokenPaths, requestTimeout
	t.Cleanup(func() { tokenPaths, requestTimeout = oldPaths, oldTimeout })
	tokenPaths, requestTimeout = []string{token}, 100*time.Millisecond
	t.Setenv("PIGGY_ADDRESS", server.URL)

	start := time.Now()
	err := requestSecrets(nil, &sanitizedEnv{}, nil)
	assert.ErrorContains(t, err, "Client.Timeout")
	assert.Less(t, time.Since(start), 5*time.Second)
}

// proxyTest points piggy-env at server with a piggy token.
func proxyTest(t *testing.T, server *httptest.Server) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	assert.NoError(t, os.WriteFile(token, []byte("piggy-token"), 0600))
	oldPaths := tokenPaths
	t.Cleanup(func() { tokenPaths = oldPaths })
	tokenPaths = []string{token}
	t.Setenv("PIGGY_ADDRESS", server.URL)
	t.Setenv("PIGGY_POD_NAME", "test-pod")
	t.Setenv("PIGGY_UID", "uid")
}

// TestRequestSecrets verifies the request sent to the proxy and how the response is injected.
func TestRequestSecrets(t *testing.T) {
	var got GetSecretPayload
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/secret", r.URL.Path)
		assert.Equal(t, "piggy-token", r.Header.Get("X-Token"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"DB_PASS":"secret","PIGGY_ALLOWED_SA":"default:sa"}`))
	}))
	defer server.Close()
	proxyTest(t, server)

	env := &sanitizedEnv{}
	refs := map[string]string{"DB_PASS": "piggy:DB_PASS", "PLAIN": "value", "MISSING": "piggy:MISSING"}
	assert.NoError(t, requestSecrets(refs, env, []byte{0xab, 0xcd}))
	assert.Equal(t, GetSecretPayload{Name: "test-pod", Resources: "pods", UID: "uid", Signature: "abcd"}, got)
	assert.ElementsMatch(t, []string{"DB_PASS=secret", "PLAIN=value", "MISSING=piggy:MISSING"}, env.Env)
}

// TestRequestSecretsErrors verifies proxy errors, redirects and invalid responses are not injected.
func TestRequestSecretsErrors(t *testing.T) {
	redirected := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		_, _ = w.Write([]byte(`{"DB_PASS":"secret"}`))
	}))
	defer target.Close()

	tests := []struct {
		name     string
		handler  http.HandlerFunc
		expected string
	}{
		{"forbidden", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("decision not allowed"))
		}, "decision not allowed"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/secret", http.StatusTemporaryRedirect)
		}, "error while requesting secret"},
		{"invalid json", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not json"))
		}, "error while translating secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(tt.handler)
			defer server.Close()
			proxyTest(t, server)
			env := &sanitizedEnv{}
			assert.ErrorContains(t, requestSecrets(map[string]string{"DB_PASS": "piggy:DB_PASS"}, env, nil), tt.expected)
			assert.Empty(t, env.Env)
		})
	}
	assert.False(t, redirected, "redirect must not be followed")
}

// TestRequestSecretsVerifyTLS verifies PIGGY_SKIP_VERIFY_TLS=false checks the proxy against PIGGY_CA_CERT.
func TestRequestSecretsVerifyTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	proxyTest(t, server)
	t.Setenv("PIGGY_SKIP_VERIFY_TLS", "false")

	assert.ErrorContains(t, requestSecrets(nil, &sanitizedEnv{}, nil), "certificate")

	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	t.Setenv("PIGGY_CA_CERT", string(ca))
	assert.NoError(t, requestSecrets(nil, &sanitizedEnv{}, nil))
}

// TestRequestSecretsDNSResolver verifies PIGGY_DNS_RESOLVER connections still verify the proxy certificate.
func TestRequestSecretsDNSResolver(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"DB_PASS":"secret"}`))
	}))
	defer server.Close()
	proxyTest(t, server)
	t.Setenv("PIGGY_DNS_RESOLVER", "tcp")

	env := &sanitizedEnv{}
	assert.NoError(t, requestSecrets(map[string]string{"DB_PASS": "piggy:DB_PASS"}, env, nil))
	assert.Equal(t, []string{"DB_PASS=secret"}, env.Env)

	t.Setenv("PIGGY_SKIP_VERIFY_TLS", "false")
	t.Setenv("PIGGY_CA_CERT", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: selfSignedCert(t)})))
	assert.ErrorContains(t, requestSecrets(nil, &sanitizedEnv{}, nil), "certificate")

	t.Setenv("PIGGY_CA_CERT", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	assert.NoError(t, requestSecrets(nil, &sanitizedEnv{}, nil))
}

// selfSignedCert returns a DER certificate unrelated to the httptest certificate.
func selfSignedCert(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	assert.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	assert.NoError(t, err)
	return der
}

// TestRequestSecretsNoToken verifies no request is sent without a service account token.
func TestRequestSecretsNoToken(t *testing.T) {
	called := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	proxyTest(t, server)
	tokenPaths = []string{filepath.Join(t.TempDir(), "missing")}
	assert.ErrorContains(t, requestSecrets(nil, &sanitizedEnv{}, nil), "no token found")
	assert.False(t, called)
}
