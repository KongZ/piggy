package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/stretchr/testify/assert"
	authv1 "k8s.io/api/authentication/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// piggyTokenService returns a service whose TokenReview accepts only piggy audience tokens for default:test-sa.
func piggyTokenService(t *testing.T, annotations map[string]string, factory AWSClientFactory) *Service {
	t.Helper()
	t.Setenv(EnvAcceptLegacyToken, "false")
	annotations[Namespace+ConfigPiggyUID] = `{"uid":"sig"}`
	_, client, svc := setupTest(newPod("default", "test-pod", "test-sa", annotations))
	mockAudienceTokenReview(client, "system:serviceaccount:default:test-sa", []string{TokenAudience})
	svc.awsFactory = factory
	return svc
}

func piggyTokenPayload() *GetSecretPayload {
	return &GetSecretPayload{Name: "test-pod", UID: "uid", Signature: "sig", Token: "piggy-token"}
}

// TestGetSecret_PiggyTokenAllowlist verifies PIGGY_ALLOWED_SA is enforced for piggy audience tokens.
func TestGetSecret_PiggyTokenAllowlist(t *testing.T) {
	tests := []struct {
		name    string
		secrets map[string]string
		allowed bool
	}{
		{"listed", map[string]string{"PIGGY_ALLOWED_SA": "default:test-sa", "DB_USER": "admin"}, true},
		{"listed among others", map[string]string{"PIGGY_ALLOWED_SA": "other:sa,default:test-sa", "DB_USER": "admin"}, true},
		{"not listed", map[string]string{"PIGGY_ALLOWED_SA": "other:sa", "DB_USER": "admin"}, false},
		{"same name in another namespace", map[string]string{"PIGGY_ALLOWED_SA": "other:test-sa", "DB_USER": "admin"}, false},
		{"no allowlist", map[string]string{"DB_USER": "admin"}, false},
	}
	for _, tt := range tests {
		t.Run("secretsmanager "+tt.name, func(t *testing.T) {
			var secretID string
			svc := piggyTokenService(t, map[string]string{}, &MockAWSClientFactory{
				GetSecretsManagerClientFunc: func(context.Context, string) (SecretsManagerClient, error) {
					return &MockSecretsManagerClient{
						GetSecretValueFunc: func(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
							secretID = *in.SecretId
							value := toJSON(t, tt.secrets)
							return &secretsmanager.GetSecretValueOutput{SecretString: &value}, nil
						},
					}, nil
				},
			})
			env, info, err := svc.GetSecret(piggyTokenPayload())
			assert.Equal(t, "default/test-sa", secretID)
			assert.Equal(t, "default:test-sa", info.ServiceAccount)
			assertAllowlistDecision(t, tt.allowed, env, err)
		})
		t.Run("ssm "+tt.name, func(t *testing.T) {
			var params []types.Parameter
			for k, v := range tt.secrets {
				name, value := "/app/"+k, v
				params = append(params, types.Parameter{Name: &name, Value: &value})
			}
			svc := piggyTokenService(t, map[string]string{Namespace + AWSSSMParameterPath: "/app"}, &MockAWSClientFactory{
				GetSSMClientFunc: func(context.Context, string) (SSMClient, error) {
					return &MockSSMClient{
						GetParametersByPathFunc: func(context.Context, *ssm.GetParametersByPathInput, ...func(*ssm.Options)) (*ssm.GetParametersByPathOutput, error) {
							return &ssm.GetParametersByPathOutput{Parameters: params}, nil
						},
					}, nil
				},
			})
			env, _, err := svc.GetSecret(piggyTokenPayload())
			assertAllowlistDecision(t, tt.allowed, env, err)
		})
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	assert.NoError(t, err)
	return string(b)
}

func assertAllowlistDecision(t *testing.T, allowed bool, env *SanitizedEnv, err error) {
	t.Helper()
	if !allowed {
		assert.ErrorIs(t, err, ErrorAuthorized)
		assert.Empty(t, *env)
		return
	}
	if assert.NoError(t, err) {
		assert.Equal(t, "admin", (*env)["DB_USER"])
		assert.NotContains(t, *env, "PIGGY_ALLOWED_SA")
	}
}

// TestGetSecret_PiggyTokenPodBinding verifies a piggy token is only accepted for the pod it is bound to.
func TestGetSecret_PiggyTokenPodBinding(t *testing.T) {
	t.Setenv(EnvAcceptLegacyToken, "false")
	annotations := map[string]string{Namespace + ConfigPiggyUID: `{"uid":"sig"}`}
	other := newPod("default", "other-pod", "test-sa", annotations)
	other.UID = "other-uid"
	_, client, svc := setupTest(newPod("default", "test-pod", "test-sa", annotations), other)
	mockAudienceTokenReview(client, "system:serviceaccount:default:test-sa", []string{TokenAudience})

	payload := piggyTokenPayload()
	payload.Name = "other-pod"
	_, _, err := svc.GetSecret(payload)
	assert.ErrorIs(t, err, ErrorAuthorized)
}

// TestGetSecret_TokenReviewErrors verifies TokenReview API failures are returned without falling back.
func TestGetSecret_TokenReviewErrors(t *testing.T) {
	forbidden := k8serrors.NewForbidden(schema.GroupResource{Group: "authentication.k8s.io", Resource: "tokenreviews"}, "", errors.New("denied"))
	tests := []struct {
		name     string
		failOn   int
		err      error
		expected string
	}{
		{"status error", 1, forbidden, "error review token"},
		{"other error", 1, errors.New("connection refused"), "connection refused"},
		{"legacy review error", 2, errors.New("connection refused"), "connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, client, svc := setupTest(newPod("default", "test-pod", "test-sa", nil))
			calls := 0
			client.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
				calls++
				if calls == tt.failOn {
					return true, nil, tt.err
				}
				return true, &authv1.TokenReview{}, nil
			})
			_, _, err := svc.GetSecret(piggyTokenPayload())
			assert.ErrorContains(t, err, tt.expected)
			assert.Equal(t, tt.failOn, calls)
		})
	}
}

// TestGetSecret_PodLookupError verifies non-NotFound pod lookup errors are returned.
func TestGetSecret_PodLookupError(t *testing.T) {
	_, client, svc := setupTest()
	mockTokenReview(client, "system:serviceaccount:default:test-sa", true)
	client.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "test-pod", errors.New("denied"))
	})
	_, _, err := svc.GetSecret(piggyTokenPayload())
	assert.ErrorContains(t, err, "error getting pod")
}

// TestGetSecret_IntegrityOffRequiresKnownUID verifies the uid must belong to the pod when integrity is off.
func TestGetSecret_IntegrityOffRequiresKnownUID(t *testing.T) {
	t.Setenv("PIGGY_ENFORCE_INTEGRITY", "")
	for _, signatures := range []string{`{"other":"sig"}`, "not-json"} {
		pod := newPod("default", "test-pod", "test-sa", map[string]string{
			Namespace + ConfigPiggyUID:              signatures,
			Namespace + ConfigPiggyEnforceIntegrity: "false",
		})
		_, client, svc := setupTest(pod)
		mockTokenReview(client, "system:serviceaccount:default:test-sa", true)
		_, _, err := svc.GetSecret(&GetSecretPayload{Name: "test-pod", UID: "uid", Token: "token"})
		assert.ErrorContains(t, err, "invalid uid")
	}
}
