package main

import (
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
