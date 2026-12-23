package service

import (
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// piggyEnvRequestTimeout and piggyEnvRetryDelay must match piggy-env
const piggyEnvRequestTimeout = 10 * time.Second
const piggyEnvRetryDelay = 500 * time.Millisecond

// startupWindowSlack covers pod status update delay and clock skew
const startupWindowSlack = 30 * time.Second

// findPiggyContainer returns the container whose PIGGY_UID matches uid and its status, if reported
func findPiggyContainer(pod *corev1.Pod, uid string) (*corev1.Container, *corev1.ContainerStatus) {
	groups := []struct {
		containers []corev1.Container
		statuses   []corev1.ContainerStatus
	}{
		{pod.Spec.InitContainers, pod.Status.InitContainerStatuses},
		{pod.Spec.Containers, pod.Status.ContainerStatuses},
	}
	for _, group := range groups {
		for i := range group.containers {
			container := &group.containers[i]
			for _, env := range container.Env {
				if env.Name != "PIGGY_UID" || env.Value != uid {
					continue
				}
				for j := range group.statuses {
					if group.statuses[j].Name == container.Name {
						return container, &group.statuses[j]
					}
				}
				return container, nil
			}
		}
	}
	return nil, nil
}

// startupWindow is the longest piggy-env can take to request secrets after the container starts
func startupWindow(container *corev1.Container) time.Duration {
	delay := time.Duration(0)
	retries := 1
	for _, env := range container.Env {
		switch env.Name {
		case "PIGGY_INITIAL_DELAY":
			if d, err := time.ParseDuration(env.Value); err == nil && d > 0 {
				delay = d
			}
		case "PIGGY_NUMBER_OF_RETRY":
			if n, err := strconv.Atoi(env.Value); err == nil && n > 0 {
				retries = n
			}
		}
	}
	return delay + time.Duration(retries)*(piggyEnvRequestTimeout+piggyEnvRetryDelay) + startupWindowSlack
}

// checkStartupWindow allows a request only while the calling container is starting
func checkStartupWindow(pod *corev1.Pod, uid string, now time.Time) error {
	container, status := findPiggyContainer(pod, uid)
	if container == nil {
		return fmt.Errorf("%s: no container with this uid: %w", pod.Name, ErrorAuthorized)
	}
	// status not reported yet, or the container is restarting
	if status == nil || status.State.Running == nil {
		return nil
	}
	window := startupWindow(container)
	if started := status.State.Running.StartedAt.Time; now.Sub(started) > window {
		return fmt.Errorf("%s: container %s started %s ago, outside the %s startup window: %w", pod.Name, container.Name, now.Sub(started).Round(time.Second), window, ErrorAuthorized)
	}
	return nil
}
