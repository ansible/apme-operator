package manifests

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func TestNetworkPolicyAllowsProbePortsAndPluginPorts(t *testing.T) {
	cr := &apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Plugins: []apmev1alpha1.PluginSpec{{Name: "orgpolicy", Image: "example/plugin:1"}},
		},
	}
	d := resolve.From(cr)
	np := APMENetworkPolicy(d)
	allowed := map[int32]bool{}
	for _, rule := range np.Spec.Ingress {
		for _, port := range rule.Ports {
			if port.Port != nil {
				allowed[port.Port.IntVal] = true
			}
		}
	}
	for _, port := range []int32{8080, 8081, 50051, 50053, 50054, 50055, 50056, 50058, 50059, 8765, 50100} {
		if !allowed[port] {
			t.Errorf("NetworkPolicy missing probe/listener port %d; allowed=%v", port, allowed)
		}
	}

	ocpDesired := resolve.FromWithOptions(&apmev1alpha1.Apme{
		ObjectMeta: metav1.ObjectMeta{Name: "apme", Namespace: "default"},
		Spec: apmev1alpha1.ApmeSpec{
			Plugins: []apmev1alpha1.PluginSpec{{Name: "orgpolicy", Image: "example/plugin:1"}},
		},
	}, resolve.Options{OpenShift: true})
	ocpAllowed := map[int32]bool{}
	for _, rule := range APMENetworkPolicy(ocpDesired).Spec.Ingress {
		for _, port := range rule.Ports {
			if port.Port != nil {
				ocpAllowed[port.Port.IntVal] = true
			}
		}
	}
	for _, port := range []int32{8080, 8081} {
		if !ocpAllowed[port] {
			t.Errorf("OpenShift NetworkPolicy missing baseline port %d", port)
		}
	}
	for _, port := range []int32{50051, 8765, 50100} {
		if ocpAllowed[port] {
			t.Errorf("OpenShift NetworkPolicy unexpectedly widened to port %d", port)
		}
	}
}
