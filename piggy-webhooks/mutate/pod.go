package mutate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/KongZ/piggy/piggy-webhooks/service"
	"github.com/rs/zerolog/log"
	corev1 "k8s.io/api/core/v1"
)

type Signature map[string]string

func getSecurityContext(config *service.PiggyConfig, podSecurityContext *corev1.PodSecurityContext) *corev1.SecurityContext {
	runAsNonRoot := true
	readOnlyRootFilesystem := true
	sc := &corev1.SecurityContext{
		AllowPrivilegeEscalation: &config.PiggyPspAllowPrivilegeEscalation,
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		ReadOnlyRootFilesystem:   &readOnlyRootFilesystem,
		RunAsNonRoot:             &runAsNonRoot,
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
	if podSecurityContext != nil && podSecurityContext.RunAsUser != nil {
		sc.RunAsUser = podSecurityContext.RunAsUser
		// a root pod UID would make runAsNonRoot block the init container
		if *podSecurityContext.RunAsUser == 0 {
			sc.RunAsNonRoot = nil
		}
	}
	return sc
}

func hasVolume(pod *corev1.Pod, name string) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == name {
			return true
		}
	}
	return false
}

func hasVolumeMount(container *corev1.Container, name string) bool {
	for _, vm := range container.VolumeMounts {
		if vm.Name == name {
			return true
		}
	}
	return false
}

// piggyTokenVolume is a pod-bound token that is only valid for the piggy audience
func piggyTokenVolume() corev1.Volume {
	expirationSeconds := int64(service.TokenExpirationSeconds)
	return corev1.Volume{
		Name: service.VolumeNamePiggyToken,
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
						Audience:          service.TokenAudience,
						ExpirationSeconds: &expirationSeconds,
						Path:              "token",
					},
				}},
			},
		},
	}
}

func (m *Mutating) mutateCommand(config *service.PiggyConfig, container *corev1.Container, pod *corev1.Pod) ([]string, bool, error) {
	// check if already mutated
	if len(container.Command) == 1 && container.Command[0] == "/piggy/piggy-env" {
		if len(container.Args) > 0 && container.Args[0] == "--" {
			// return original command (skipping the --)
			return container.Args[1:], false, nil
		}
		return container.Args, false, nil
	}
	entry := container.Command
	// if the container has no explicitly specified command
	if len(entry) == 0 {
		// read docker image
		imageConfig, err := m.registry.GetImageConfig(m.context, config, pod.Namespace, *container, pod.Spec)
		if err != nil {
			return nil, false, err
		}
		entry = append(entry, imageConfig.Entrypoint...)
		// If no Args are defined we can use the Docker CMD from the image
		// https://kubernetes.io/docs/tasks/inject-data-application/define-command-argument-container/#notes
		if len(container.Args) == 0 {
			entry = append(entry, imageConfig.Cmd...)
		}
	}
	// append containers arguments
	entry = append(entry, container.Args...)
	// prepend piggy-env
	// insert --
	args := make([]string, len(entry)+1)
	args[0] = "--"
	copy(args[1:], entry)
	container.Command = []string{"/piggy/piggy-env"}
	container.Args = args
	return entry, true, nil
}

func (m *Mutating) mutateContainer(uid string, config *service.PiggyConfig, container *corev1.Container, pod *corev1.Pod) (string, bool, error) {
	mutate := false
	mutated := false
	var envVars []corev1.EnvVar
	if len(container.EnvFrom) > 0 {
		envFrom, err := m.LookForEnvFrom(container.EnvFrom, pod.Namespace)
		if err != nil {
			return "", false, fmt.Errorf("unable to read envFrom: %v", err)
		}
		envVars = append(envVars, envFrom...)
	}
	for _, env := range container.Env {
		if env.ValueFrom != nil {
			valueFrom, err := m.LookForValueFrom(env, pod.Namespace)
			if err != nil {
				return "", false, fmt.Errorf("unable to read valueFrom: %v", err)
			}
			if valueFrom != nil {
				envVars = append(envVars, *valueFrom)
			}
		} else {
			envVars = append(envVars, env)
		}
	}
	for _, env := range envVars {
		if strings.HasPrefix(env.Value, service.PrefixPiggy) {
			mutate = true
			break
		}
	}
	if !mutate {
		log.Debug().Str("namespace", pod.Namespace).Msgf("Skip mutating '%s' container ...", container.Name)
		return "", false, nil
	}
	// env vars to inject
	envs := []corev1.EnvVar{
		{
			Name:  "PIGGY_AWS_SECRET_NAME",
			Value: config.AWSSecretName,
		},
		{
			Name:  "PIGGY_AWS_REGION",
			Value: config.AWSRegion,
		},
		{
			Name:  "PIGGY_AWS_SSM_PARAMETER_PATH",
			Value: config.AWSSSMParameterPath,
		},
	}
	if config.Debug {
		envs = append(envs, corev1.EnvVar{Name: "PIGGY_DEBUG", Value: "true"})
	}
	if config.Standalone {
		envs = append(envs, corev1.EnvVar{Name: "PIGGY_STANDALONE", Value: "true"})
	} else if config.PiggyAddress != "" {
		// Leave existing workload settings intact when the client supplies the default.
		if config.PiggySkipVerifyTLS != "" {
			envs = append(envs, corev1.EnvVar{Name: "PIGGY_SKIP_VERIFY_TLS", Value: config.PiggySkipVerifyTLS})
		}
		envs = append(envs, corev1.EnvVar{
			Name:  "PIGGY_ADDRESS",
			Value: config.PiggyAddress,
		}, corev1.EnvVar{
			Name: "PIGGY_POD_NAME",
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					FieldPath: "metadata.name",
				},
			},
		}, corev1.EnvVar{
			Name:  "PIGGY_UID",
			Value: uid,
		})
	}
	if config.PiggyIgnoreNoEnv {
		envs = append(envs, corev1.EnvVar{Name: "PIGGY_IGNORE_NO_ENV", Value: "true"})
	}
	if config.PiggyDNSResolver != "" {
		envs = append(envs, corev1.EnvVar{Name: "PIGGY_DNS_RESOLVER", Value: config.PiggyDNSResolver})
	}
	if config.PiggyInitialDelay != "" {
		if _, err := time.ParseDuration(config.PiggyInitialDelay); err == nil {
			envs = append(envs, corev1.EnvVar{Name: "PIGGY_INITIAL_DELAY", Value: config.PiggyInitialDelay})
		}
	}
	if config.PiggyNumberOfRetry > 0 {
		val := strconv.FormatInt(int64(config.PiggyNumberOfRetry), 10)
		envs = append(envs, corev1.EnvVar{Name: "PIGGY_NUMBER_OF_RETRY", Value: val})
	}

	for _, env := range envs {
		found := false
		for i, cEnv := range container.Env {
			if cEnv.Name == env.Name {
				if !reflect.DeepEqual(container.Env[i], env) {
					container.Env[i] = env
					mutated = true
				}
				found = true
				break
			}
		}
		if !found {
			container.Env = append(container.Env, env)
			mutated = true
		}
	}

	log.Debug().Str("namespace", pod.Namespace).Msgf("Modifying volume mounts '%s' containers ...", container.Name)
	foundVolumeMount := false
	for _, vm := range container.VolumeMounts {
		if vm.Name == service.VolumeNamePiggy {
			foundVolumeMount = true
			break
		}
	}
	if !foundVolumeMount {
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
			Name:      service.VolumeNamePiggy,
			MountPath: "/piggy/",
		})
		mutated = true
	}
	if !config.Standalone && !hasVolumeMount(container, service.VolumeNamePiggyToken) {
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
			Name:      service.VolumeNamePiggyToken,
			MountPath: service.TokenMountPath,
			ReadOnly:  true,
		})
		mutated = true
	}
	log.Debug().Str("namespace", pod.Namespace).Msgf("Modifying command '%s' containers ...", container.Name)
	var args []string
	var err error
	var commandMutated bool
	if args, commandMutated, err = m.mutateCommand(config, container, pod); err != nil {
		return "", false, fmt.Errorf("unable to mutate '%s' container command: %w", container.Name, err)
	}
	if commandMutated {
		mutated = true
	}
	// signature
	sig := strings.TrimSpace(strings.Join(args, " "))
	h := sha256.New()
	_, err = h.Write([]byte(sig))
	if err != nil {
		log.Error().Msgf("%v", err)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), mutated, nil
}

// MutatePod mutate pod
func (m *Mutating) MutatePod(config *service.PiggyConfig, pod *corev1.Pod) (interface{}, error) {
	start := time.Now()
	// Mutate pod only when it containing piggysec.com/aws-secret-name or piggysec.com/aws-ssm-parameter-path or piggysec.com/piggy-address annotation
	if config.AWSSecretName != "" || config.AWSSSMParameterPath != "" || config.PiggyAddress != "" {
		wasMutated := false
		signature := make(Signature)
		log.Debug().Str("namespace", pod.Namespace).Msgf("Adding volumes to podspec ...")
		foundVolume := false
		for _, v := range pod.Spec.Volumes {
			if v.Name == service.VolumeNamePiggy {
				foundVolume = true
				break
			}
		}
		if !foundVolume {
			pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
				Name: service.VolumeNamePiggy,
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{
						Medium: corev1.StorageMediumMemory,
					},
				},
			})
			wasMutated = true
		}
		if !config.Standalone && !hasVolume(pod, service.VolumeNamePiggyToken) {
			pod.Spec.Volumes = append(pod.Spec.Volumes, piggyTokenVolume())
			wasMutated = true
		}
		log.Debug().Str("namespace", pod.Namespace).Msgf("Mutating init-containers ...")
		for i := range pod.Spec.InitContainers {
			var err error
			var mutated bool
			uid := m.generateUID()
			sig, mutated, err := m.mutateContainer(uid, config, &pod.Spec.InitContainers[i], pod)
			if err != nil {
				return nil, err
			}
			if mutated {
				wasMutated = true
			}
			if sig != "" {
				signature[uid] = sig
			}
		}
		log.Debug().Str("namespace", pod.Namespace).Msgf("Inserting init-container to podspec ...")
		foundInitContainer := false
		for _, c := range pod.Spec.InitContainers {
			if c.Name == "install-piggy-env" {
				foundInitContainer = true
				break
			}
		}
		if !foundInitContainer {
			initContainers := make([]corev1.Container, len(pod.Spec.InitContainers)+1)
			copy(initContainers[1:], pod.Spec.InitContainers)
			initContainers[0] = corev1.Container{
				Name:            "install-piggy-env",
				Image:           config.PiggyImage,
				ImagePullPolicy: config.PiggyImagePullPolicy,
				Args:            []string{"install", "/piggy"},
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      service.VolumeNamePiggy,
						MountPath: "/piggy/",
					},
				},
				SecurityContext: getSecurityContext(config, pod.Spec.SecurityContext),
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    config.PiggyResourceCPULimit,
						corev1.ResourceMemory: config.PiggyResourceMemoryLimit,
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    config.PiggyResourceCPURequest,
						corev1.ResourceMemory: config.PiggyResourceMemoryRequest,
					},
				},
			}
			pod.Spec.InitContainers = initContainers
			wasMutated = true
		}
		log.Debug().Str("namespace", pod.Namespace).Msgf("Mutating containers ...")
		for i := range pod.Spec.Containers {
			var err error
			var mutated bool
			uid := m.generateUID()
			sig, mutated, err := m.mutateContainer(uid, config, &pod.Spec.Containers[i], pod)
			if err != nil {
				return nil, err
			}
			if mutated {
				wasMutated = true
			}
			if sig != "" {
				signature[uid] = sig
			}
		}
		bytes, err := json.Marshal(&signature)
		if err != nil {
			return nil, fmt.Errorf("marshaling signature: %v", err)
		}
		if pod.Annotations[service.Namespace+service.ConfigPiggyUID] != string(bytes) {
			pod.Annotations[service.Namespace+service.ConfigPiggyUID] = string(bytes)
			wasMutated = true
		}
		// log
		logEvent := log.Info().Str("namespace", pod.Namespace)
		if pod.Name == "" && len(pod.OwnerReferences) > 0 {
			if !wasMutated {
				logEvent.Str("owner", pod.OwnerReferences[0].Name).Msgf("Mutation is skipped since it was already mutated for %s '%s'", pod.OwnerReferences[0].Kind, pod.OwnerReferences[0].Name)
			} else {
				logEvent.Str("owner", pod.OwnerReferences[0].Name).Msgf("Pod of %s '%s' has been mutated (took %s)", pod.OwnerReferences[0].Kind, pod.OwnerReferences[0].Name, time.Since(start))
			}
		} else {
			if !wasMutated {
				logEvent.Str("pod_name", pod.Name).Msgf("Mutation is skipped since it was already mutated for pod '%s'", pod.Name)
			} else {
				logEvent.Str("pod_name", pod.Name).Msgf("Pod '%s' has been mutated (took %s)", pod.Name, time.Since(start))
			}
		}
		return pod, nil
	}
	log.Debug().Str("namespace", pod.Namespace).Str("pod_name", pod.Name).Msg("Skip mutating pod: No piggy annotations found.")
	return nil, nil
}
