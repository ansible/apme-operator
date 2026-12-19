package postgres

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestStatefulSetUsesConfiguredPullPolicy(t *testing.T) {
	tests := []struct {
		name string
		cr   *apmev1alpha1.Apme
		want corev1.PullPolicy
	}{
		{
			name: "default",
			cr:   &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"}},
			want: corev1.PullIfNotPresent,
		},
		{
			name: "explicit Always",
			cr: &apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
				Spec: apmev1alpha1.ApmeSpec{
					Image: apmev1alpha1.ImageSpec{PullPolicy: corev1.PullAlways},
				},
			},
			want: corev1.PullAlways,
		},
		{
			name: "explicit Never",
			cr: &apmev1alpha1.Apme{
				ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
				Spec: apmev1alpha1.ApmeSpec{
					Image: apmev1alpha1.ImageSpec{PullPolicy: corev1.PullNever},
				},
			},
			want: corev1.PullNever,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := resolve.From(tt.cr)
			sts := StatefulSet(d)
			if got := sts.Spec.Template.Spec.InitContainers[0].ImagePullPolicy; got != tt.want {
				t.Errorf("init container ImagePullPolicy = %q, want %q", got, tt.want)
			}
			if got := sts.Spec.Template.Spec.Containers[0].ImagePullPolicy; got != tt.want {
				t.Errorf("postgres container ImagePullPolicy = %q, want %q", got, tt.want)
			}
		})
	}
}
