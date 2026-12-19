package containers

import corev1 "k8s.io/api/core/v1"

// HardenedSecurityContext is the container-level hardening baseline shared by
// all operand containers. It deliberately leaves runAsNonRoot and runAsUser
// unset: forcing runAsNonRoot=true without a numeric non-root UID makes kubelet
// reject images whose USER is non-numeric (for example the default Abbenay
// image's "USER abbenay") or whose custom plugin/Postgres image expects a
// different user.
func HardenedSecurityContext() *corev1.SecurityContext {
	allowPrivilegeEscalation := false
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: &allowPrivilegeEscalation,
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

// HardenedPodSecurityContext is the pod-level hardening baseline. fsGroup is
// intentionally unset so OpenShift SCCs can assign the namespace range.
// runAsNonRoot/runAsUser are intentionally unset for the same reason as
// HardenedSecurityContext.
func HardenedPodSecurityContext() *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}
