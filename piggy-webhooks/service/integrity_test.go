package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func strictPod(env []corev1.EnvVar, status *corev1.ContainerStatus) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "test-pod"},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "init", Env: []corev1.EnvVar{{Name: "PIGGY_UID", Value: "init-uid"}}}},
			Containers:     []corev1.Container{{Name: "app", Env: append([]corev1.EnvVar{{Name: "PIGGY_UID", Value: "app-uid"}}, env...)}},
		},
	}
	if status != nil {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{*status}
	}
	return pod
}

func running(name string, started time.Time) *corev1.ContainerStatus {
	return &corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}}}
}

// TestStartupWindow verifies the window covers piggy-env delay and retries.
func TestStartupWindow(t *testing.T) {
	assert.Equal(t, 40500*time.Millisecond, startupWindow(&corev1.Container{}))
	c := &corev1.Container{Env: []corev1.EnvVar{{Name: "PIGGY_INITIAL_DELAY", Value: "2s"}, {Name: "PIGGY_NUMBER_OF_RETRY", Value: "10"}}}
	assert.Equal(t, 137*time.Second, startupWindow(c))
}

// TestCheckStartupWindow covers strict mode decisions.
func TestCheckStartupWindow(t *testing.T) {
	now := time.Now()

	// just started
	assert.NoError(t, checkStartupWindow(strictPod(nil, running("app", now.Add(-5*time.Second))), "app-uid", now))
	// running for an hour
	assert.ErrorIs(t, checkStartupWindow(strictPod(nil, running("app", now.Add(-time.Hour))), "app-uid", now), ErrorAuthorized)
	// retries extend the window
	retries := []corev1.EnvVar{{Name: "PIGGY_NUMBER_OF_RETRY", Value: "10"}}
	assert.NoError(t, checkStartupWindow(strictPod(retries, running("app", now.Add(-2*time.Minute))), "app-uid", now))
	// status not reported yet, or restarting
	assert.NoError(t, checkStartupWindow(strictPod(nil, nil), "app-uid", now))
	waiting := &corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}}
	assert.NoError(t, checkStartupWindow(strictPod(nil, waiting), "app-uid", now))
	// init containers are matched by uid
	assert.NoError(t, checkStartupWindow(strictPod(nil, running("app", now.Add(-time.Hour))), "init-uid", now))
	// unknown uid
	assert.ErrorIs(t, checkStartupWindow(strictPod(nil, nil), "other-uid", now), ErrorAuthorized)
}

// TestGetSecret_Strict verifies strict mode rejects a container that started long ago.
func TestGetSecret_Strict(t *testing.T) {
	pod := strictPod(nil, running("app", time.Now().Add(-time.Hour)))
	pod.Namespace, pod.UID, pod.Spec.ServiceAccountName = "default", "pod-uid", "test-sa"
	pod.Annotations = map[string]string{
		Namespace + ConfigPiggyUID:              `{"app-uid":"sig"}`,
		Namespace + ConfigPiggyEnforceIntegrity: "strict",
	}
	_, client, svc := setupTest(pod)
	mockTokenReview(client, "system:serviceaccount:default:test-sa", true)
	_, _, err := svc.GetSecret(&GetSecretPayload{Name: "test-pod", UID: "app-uid", Signature: "sig", Token: "token"})
	assert.ErrorIs(t, err, ErrorAuthorized)
}
