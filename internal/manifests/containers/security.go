package containers

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/ansible/apme-operator/internal/resolve"
)

// HardenedSecurityContext is the container-level hardening baseline shared by
// all operand containers. It deliberately leaves runAsNonRoot and runAsUser
// unset: pod-level defaults (or OpenShift SCCs) supply UIDs without breaking
// images whose USER is non-numeric (for example the default Abbenay image).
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

// HardenedPodSecurityContext is the pod-level hardening baseline plus resolved
// runAsUser/runAsGroup/fsGroup/runAsNonRoot values. On OpenShift those fields
// remain nil unless explicitly configured so restricted-v2 SCCs can assign the
// namespace range; on vanilla Kubernetes they are populated with image-compatible
// defaults so volumes are writable and restricted Pod Security admission passes.
func HardenedPodSecurityContext(sc resolve.SecurityContextValues) *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		RunAsNonRoot: sc.RunAsNonRoot,
		RunAsUser:    sc.RunAsUser,
		RunAsGroup:   sc.RunAsGroup,
		FSGroup:      sc.FSGroup,
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}
