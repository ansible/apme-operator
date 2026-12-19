package containers

import corev1 "k8s.io/api/core/v1"

// RestrictedSecurityContext is the container-level restricted Pod Security baseline.
func RestrictedSecurityContext() *corev1.SecurityContext {
	runAsNonRoot := true
	allowPrivilegeEscalation := false
	return &corev1.SecurityContext{
		RunAsNonRoot:             &runAsNonRoot,
		AllowPrivilegeEscalation: &allowPrivilegeEscalation,
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

// RestrictedPodSecurityContext is the pod-level restricted Pod Security baseline.
// fsGroup is intentionally unset so OpenShift SCCs can assign the namespace range.
func RestrictedPodSecurityContext() *corev1.PodSecurityContext {
	runAsNonRoot := true
	return &corev1.PodSecurityContext{
		RunAsNonRoot: &runAsNonRoot,
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}
