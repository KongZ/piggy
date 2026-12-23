package service

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
)

var (
	EmptyMap = make(map[string]string)
	// ErrorAuthorized when requestor does not have a permission
	ErrorAuthorized = errors.New("decision not allowed")
)

const VolumeNamePiggy = "piggy-env"

// TokenAudience is the audience of the projected token piggy-env sends to the webhook
const TokenAudience = "piggy"

// VolumeNamePiggyToken is the projected service account token volume
const VolumeNamePiggyToken = "piggy-token"

// TokenMountPath is where the piggy token is mounted; piggy-env reads TokenMountPath/token
// #nosec G101 it is not a credential
const TokenMountPath = "/var/run/secrets/piggysec.com/serviceaccount"

// TokenExpirationSeconds is the projected token lifetime; the kubelet refreshes it before expiry
const TokenExpirationSeconds = 600

// EnvAcceptLegacyToken lets /secret accept Kubernetes API audience tokens from piggy-env older than 0.8.3
const EnvAcceptLegacyToken = "PIGGY_ACCEPT_LEGACY_TOKEN"
const PrefixPiggy = "piggy:"

const Namespace = "piggysec.com/"
const AWSSecretName = "aws-secret-name"              // AWS secret name
const AWSSSMParameterPath = "aws-ssm-parameter-path" // AWS SSM parameter path
// AWSSecretVersion AWS secret version
// #nosec G101 it is not a credential
const AWSSecretVersion = "aws-secret-version"
const ConfigAWSRegion = "aws-region"                                                  // AWS secret's region
const ConfigPiggyEnvImage = "piggy-env-image"                                         // The piggy-env image URL
const ConfigPiggyEnvImagePullPolicy = "piggy-env-image-pull-policy"                   // The piggy-env image pull policy
const ConfigPiggyEnvResourceCPURequest = "piggy-env-resource-cpu-request"             // The piggy-env init-container cpu request
const ConfigPiggyEnvResourceMemoryRequest = "piggy-env-resource-memory-request"       // The piggy-env init-container memory request
const ConfigPiggyEnvResourceCPULimit = "piggy-env-resource-cpu-limit"                 // The piggy-env init-container cpu limit
const ConfigPiggyEnvResourceMemoryLimit = "piggy-env-resource-memory-limit"           // The piggy-env init-container memory request
const ConfigPiggyPSPAllowPrivilegeEscalation = "piggy-psp-allow-privilege-escalation" // Default to false; not allow init-container to run as root
const ConfigPiggyAddress = "piggy-address"                                            // The endpoint of piggy-webhook
const ConfigPiggySkipVerifyTLS = "piggy-skip-verify-tls"                              // Default to true; Allow to skip verify TLS connection at piggy-address
const ConfigPiggyUID = "piggy-uid"                                                    // A piggy uid
const ConfigPiggyIgnoreNoEnv = "piggy-ignore-no-env"                                  // Default to false; Exit piggy-env if no environment variable found on secret manager
const ConfigPiggyEnforceIntegrity = "piggy-enforce-integrity"                         // Default to true; Check the command integrity before run.
const ConfigDebug = "debug"                                                           // Enable debuging log
// ConfigImagePullSecret Container image pull secret
// #nosec G101 it is not a credential
const ConfigImagePullSecret = "image-pull-secret"

// ConfigImagePullSecretNamespace Container image pull secret namespace
// #nosec G101 it is not a credential
const ConfigImagePullSecretNamespace = "image-pull-secret-namespace"

// EnvAllowCrossNamespaceImagePullSecret is a webhook-only setting; pods cannot override it.
// #nosec G101 it is not a credential
const EnvAllowCrossNamespaceImagePullSecret = "PIGGY_ALLOW_CROSS_NAMESPACE_IMAGE_PULL_SECRET"
const ConfigImageSkipVerifyRegistry = "image-skip-verify-registry" // Default to false; not verify the registry
const ConfigStandalone = "standalone"                              // Default to false; use piggy-webhook to read secrets instead of pod
const ConfigPiggyDNSResolver = "piggy-dns-resolver"                // Default to ""; Set Golang DNS resolver such as `tcp`, `udp`. See https://pkg.go.dev/net
const ConfigPiggyInitialDelay = "piggy-initial-delay"              // Default to 0; Delay n[ns|us|ms|s|m|h] before requesting secret from piggy-webhooks or secret-manager e.g. 1s (1 second)
const ConfigPiggyNumberOfRetry = "piggy-number-of-retry"           // Default to 0; Set number of retry retrieving secrets before giving up
// ConfigPiggyEnforceServiceAccount lets pods require an allowlist when the webhook makes it optional.
const ConfigPiggyEnforceServiceAccount = "piggy-enforce-service-account"
const ConfigPiggyDefaultSecretNamePrefix = "piggy-default-secret-name-prefix" // Default to ""; Set default prefix string for secret name
const ConfigPiggyDefaultSecretNameSuffix = "piggy-default-secret-name-suffix" // Default to ""; Set default suffix string for secret name

type PiggyConfig struct {
	PiggyImage                       string            `json:"piggyImage"`
	PiggyImagePullPolicy             corev1.PullPolicy `json:"piggyImagePullPolicy"`
	PiggyResourceCPURequest          resource.Quantity `json:"piggyResourceCPURequest"`
	PiggyResourceMemoryRequest       resource.Quantity `json:"piggyResourceMemoryRequest"`
	PiggyResourceCPULimit            resource.Quantity `json:"piggyResourceCPULimit"`
	PiggyResourceMemoryLimit         resource.Quantity `json:"piggyResourceMemoryLimit"`
	PiggyPspAllowPrivilegeEscalation bool              `json:"piggyPspAllowPrivilegeEscalation"`
	PiggyAddress                     string            `json:"piggyAddress"`
	PiggySkipVerifyTLS               string            `json:"piggySkipVerifyTLS"`
	PiggyUID                         string            `json:"piggyUID"`
	PiggyIgnoreNoEnv                 bool              `json:"piggyIgnoreNoEnv"`
	PiggyEnforceIntegrity            IntegrityMode     `json:"piggyEnforceIntegrity"`
	AWSSecretName                    string            `json:"awsSecretName"`
	AWSRegion                        string            `json:"awsRegion"`
	AWSSSMParameterPath              string            `json:"awsSSMParameterPath"`
	AWSSecretVersion                 string            `json:"awsSecretVersion"`
	Debug                            bool              `json:"debug"`
	ImagePullSecret                  string            `json:"imagePullSecret"`
	ImagePullSecretNamespace         string            `json:"imagePullSecretNamespace"`
	ImageSkipVerifyRegistry          bool              `json:"imageSkipVerifyRegistry"`
	Standalone                       bool              `json:"standalone"`
	PiggyDNSResolver                 string            `json:"piggyDNSResolver"`
	PiggyInitialDelay                string            `json:"piggyInitialDelay"`
	PiggyNumberOfRetry               int               `json:"piggyNumberOfRetry"`
	// use only when injecting secrets
	PiggyEnforceServiceAccount   bool   `json:"piggyEnforceServiceAccount"`
	PiggyDefaultSecretNamePrefix string `json:"piggyDefaultSecretNamePrefix"`
	PiggyDefaultSecretNameSuffix string `json:"piggyDefaultSecretNameSuffix"`
	//
	PodServiceAccountName string
}

type Service struct {
	context    context.Context
	k8sClient  kubernetes.Interface
	awsFactory AWSClientFactory
}

// NewService new service
func NewService(ctx context.Context, k8sClient kubernetes.Interface) *Service {
	svc := &Service{
		context:    ctx,
		k8sClient:  k8sClient,
		awsFactory: &DefaultAWSClientFactory{},
	}
	return svc
}

// GetEnv get environment value or return default value if not found
func GetEnv(name string, defaultValue string) string {
	val := os.Getenv(name)
	if val == "" {
		return defaultValue
	}
	return val
}

// GetEnvBool get environment value as bool or return default value if not found
func GetEnvBool(name string, defaultValue bool) bool {
	val := os.Getenv(name)
	if val == "" {
		return defaultValue
	}
	b, err := strconv.ParseBool(val)
	if err != nil {
		return defaultValue
	}
	return b
}

// GetEnvInt get environment value as int or return default value if not found
func GetEnvInt(name string, defaultValue int) int {
	val := os.Getenv(name)
	if val == "" {
		return defaultValue
	}
	b, err := strconv.ParseInt(val, 10, 0)
	if err != nil {
		return defaultValue
	}
	return int(b)
}

// GetStringValue get a string value from annotation map
func GetStringValue(annotations map[string]string, name string, defaultValue string) string {
	if val, ok := annotations[Namespace+name]; ok {
		return val
	}
	envName := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	return GetEnv(envName, defaultValue)
}

// GetBoolValue get a boolean value from annotation map
func GetBoolValue(annotations map[string]string, name string, defaultValue bool) bool {
	if val, ok := annotations[Namespace+name]; ok {
		if b, err := strconv.ParseBool(val); err == nil {
			return b
		}
	}
	envName := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	return GetEnvBool(envName, defaultValue)
}

// IntegrityMode is the piggy-enforce-integrity level; higher values are stricter
type IntegrityMode int

const (
	IntegrityOff       IntegrityMode = iota // "false"
	IntegritySignature                      // "true": the command must match the signature
	IntegrityStrict                         // "strict": signature, and only while the container is starting
)

func parseIntegrityMode(value string) (IntegrityMode, bool) {
	if strings.EqualFold(value, "strict") {
		return IntegrityStrict, true
	}
	enforce, err := strconv.ParseBool(value)
	if err != nil {
		return IntegrityOff, false
	}
	if enforce {
		return IntegritySignature, true
	}
	return IntegrityOff, true
}

// GetEnforceIntegrity uses the webhook PIGGY_ENFORCE_INTEGRITY as the minimum mode; pods may choose a stricter one.
// When the webhook value is unset, pods choose freely and default to "true".
func GetEnforceIntegrity(annotations map[string]string) IntegrityMode {
	minimum, mode := IntegrityOff, IntegritySignature
	if serverValue := os.Getenv("PIGGY_ENFORCE_INTEGRITY"); serverValue != "" {
		serverMode, ok := parseIntegrityMode(serverValue)
		if !ok {
			serverMode = IntegritySignature
		}
		minimum, mode = serverMode, serverMode
	}
	if podMode, ok := parseIntegrityMode(annotations[Namespace+ConfigPiggyEnforceIntegrity]); ok {
		mode = podMode
	}
	return max(mode, minimum)
}

// GetIntValue get a int value from annotation map
func GetIntValue(annotations map[string]string, name string, defaultValue int) int {
	if val, ok := annotations[Namespace+name]; ok {
		b, err := strconv.ParseInt(val, 10, 0)
		if err != nil {
			return defaultValue
		}
		return int(b)
	}
	envName := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	return GetEnvInt(envName, defaultValue)
}
