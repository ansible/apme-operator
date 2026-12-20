package manifests

import (
	"github.com/ansible/apme-operator/internal/resolve"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// RouteDesiredHostAnnotation records the CR-desired Route host (may be empty).
// Used to detect host intent changes without confusing OpenShift-assigned hosts.
const RouteDesiredHostAnnotation = "apme.ansible.com/desired-host"

func routeUnstructured(name, component, host, svc, path string, d resolve.Desired) *unstructured.Unstructured {
	spec := map[string]interface{}{
		"to": map[string]interface{}{
			"kind":   "Service",
			"name":   svc,
			"weight": int64(100),
		},
		"port": map[string]interface{}{
			"targetPort": "http",
		},
		"tls": map[string]interface{}{
			"termination":                   d.RouteTermination,
			"insecureEdgeTerminationPolicy": d.RouteInsecureEdgeTerminationPolicy,
		},
	}
	if tls, ok := spec["tls"].(map[string]interface{}); ok {
		if d.RouteTLSCertificate != "" && d.RouteTLSKey != "" {
			tls["certificate"] = d.RouteTLSCertificate
			tls["key"] = d.RouteTLSKey
		}
		if d.RouteTLSCA != "" {
			tls["caCertificate"] = d.RouteTLSCA
		}
	}
	// Omit empty host so OpenShift can assign *.apps.<domain>.
	if host != "" {
		spec["host"] = host
	}
	if path != "" {
		spec["path"] = path
	}
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "route.openshift.io/v1",
		"kind":       "Route",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": d.Namespace,
			"labels":    toUnstructuredStringMap(labels(d, component)),
			"annotations": map[string]interface{}{
				RouteDesiredHostAnnotation: host,
			},
		},
		"spec": spec,
	}}
	return u
}

func toUnstructuredStringMap(in map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// DesiredRoutes returns the Routes desired for the active UI/API configuration.
func DesiredRoutes(d resolve.Desired) []*unstructured.Unstructured {
	var routes []*unstructured.Unstructured
	if d.UI {
		routes = append(routes, UIRoute(d))
	}
	return append(routes, APIRoute(d))
}

// UIRoute is the UI Route at / when UI is on.
func UIRoute(d resolve.Desired) *unstructured.Unstructured {
	return routeUnstructured(d.Name+"-ui", componentUI, d.RouteHost, d.Name+"-ui", "", d)
}

// APIRoute exposes the Gateway on the API prefix when the UI shares its host.
func APIRoute(d resolve.Desired) *unstructured.Unstructured {
	path := ""
	if d.UI {
		path = d.GatewayPath()
	}
	return routeUnstructured(d.Name+"-api", componentGateway, d.RouteHost, d.Name+"-gateway", path, d)
}
