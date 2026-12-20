package manifests

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/ansible/apme-operator/internal/resolve"
)

func tcpNPPort(p int32) networkingv1.NetworkPolicyPort {
	proto := corev1.ProtocolTCP
	port := intstr.FromInt32(p)
	return networkingv1.NetworkPolicyPort{Protocol: &proto, Port: &port}
}

func labelSelector(m map[string]string) metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: m}
}

// APMENetworkPolicy allows ingress to Gateway/UI and the container probe ports.
// Probe ports must be reachable from the node/kubelet on CNIs that enforce
// NetworkPolicy for node-to-pod traffic. Sources remain unrestricted as before
// for Gateway/UI exposure; the additional ports only match in-pod listeners and
// loopback-facing validators/plugin sidecars.
func APMENetworkPolicy(d resolve.Desired) *networkingv1.NetworkPolicy {
	ports := []networkingv1.NetworkPolicyPort{tcpNPPort(8080)}
	if d.UI {
		ports = append(ports, tcpNPPort(8081))
	}
	if !d.OpenShift {
		// Vanilla CNIs may enforce NetworkPolicy on kubelet/node probe traffic.
		// Add pod-local probe/listener ports; sources remain unrestricted as for
		// 8080/8081. OpenShift OVN-K keeps the original narrow policy.
		ports = append(ports,
			tcpNPPort(50051), // engine gRPC
			tcpNPPort(50053), // ansible validator
			tcpNPPort(50054), // OPA validator
			tcpNPPort(50055), // native validator
			tcpNPPort(50056), // gitleaks
			tcpNPPort(50058), // collection health
			tcpNPPort(50059), // dep audit
			tcpNPPort(8765),  // galaxy proxy
		)
		if d.Abbenay {
			ports = append(ports, tcpNPPort(8787))
		}
		for _, plugin := range d.Plugins {
			ports = append(ports, tcpNPPort(plugin.Port))
		}
	}
	return &networkingv1.NetworkPolicy{
		TypeMeta:   typeMeta("NetworkPolicy", "networking.k8s.io/v1"),
		ObjectMeta: meta(d.Name+"-engine", d.Namespace, componentEngine, d),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: labelSelector(selectorLabels(d, componentEngine)),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{Ports: ports},
			},
		},
	}
}

// PostgresNetworkPolicy allows :5432 only from APME engine pods.
func PostgresNetworkPolicy(d resolve.Desired) *networkingv1.NetworkPolicy {
	from := labelSelector(selectorLabels(d, componentEngine))
	return &networkingv1.NetworkPolicy{
		TypeMeta:   typeMeta("NetworkPolicy", "networking.k8s.io/v1"),
		ObjectMeta: meta(d.Name+"-postgres", d.Namespace, componentPostgres, d),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: labelSelector(selectorLabels(d, componentPostgres)),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From:  []networkingv1.NetworkPolicyPeer{{PodSelector: &from}},
				Ports: []networkingv1.NetworkPolicyPort{tcpNPPort(5432)},
			}},
		},
	}
}
