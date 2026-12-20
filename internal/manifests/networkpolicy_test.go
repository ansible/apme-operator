package manifests

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestNetworkPolicyStaysNarrowForProbeSafety(t *testing.T) {
	for _, openShift := range []bool{false, true} {
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
			Spec: apmev1alpha1.ApmeSpec{
				Plugins: []apmev1alpha1.PluginSpec{{Name: "orgpolicy", Image: "example/plugin:1"}},
			},
		}
		d := resolve.FromWithOptions(cr, resolve.Options{OpenShift: openShift})
		np := APMENetworkPolicy(d)
		allowed := map[int32]bool{}
		for _, rule := range np.Spec.Ingress {
			for _, port := range rule.Ports {
				if port.Port != nil {
					allowed[port.Port.IntVal] = true
				}
			}
		}
		for _, port := range []int32{8080, 8081} {
			if !allowed[port] {
				t.Errorf("openShift=%v NetworkPolicy missing exposure port %d", openShift, port)
			}
		}
		for _, port := range []int32{50051, 50053, 50054, 50055, 50056, 50058, 50059, 8765, 8787, 50100} {
			if allowed[port] {
				t.Errorf("openShift=%v NetworkPolicy unexpectedly allows internal port %d", openShift, port)
			}
		}
	}
}

func TestNetworkPolicyPluginProbePortsOptIn(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Plugins:       []apmev1alpha1.PluginSpec{{Name: "orgpolicy", Image: "example/plugin:1"}},
			NetworkPolicy: apmev1alpha1.NetworkPolicySpec{AllowPluginProbePorts: true},
		},
	}
	d := resolve.From(cr)
	allowed := map[int32]bool{}
	for _, rule := range APMENetworkPolicy(d).Spec.Ingress {
		for _, port := range rule.Ports {
			if port.Port != nil {
				allowed[port.Port.IntVal] = true
			}
		}
	}
	if !allowed[50100] {
		t.Fatalf("opt-in plugin probe port 50100 missing; allowed=%v", allowed)
	}
	if allowed[50051] || allowed[8765] {
		t.Fatalf("opt-in must only add plugin ports, allowed=%v", allowed)
	}
}
