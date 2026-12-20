package main

import (
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestResolveCapabilities(t *testing.T) {
	tests := []struct {
		name       string
		hasRoute   bool
		routeKnown bool
		hasSCC     bool
		sccKnown   bool
		wantRoute  bool
		wantOpen   bool
	}{
		{name: "vanilla", routeKnown: true, sccKnown: true},
		{
			name: "openshift", hasRoute: true, routeKnown: true,
			hasSCC: true, sccKnown: true, wantRoute: true, wantOpen: true,
		},
		{
			name:     "route crd on vanilla keeps vanilla security",
			hasRoute: true, routeKnown: true, sccKnown: true,
			wantRoute: true,
		},
		{
			name:       "unknown scc defaults to openshift-safe",
			routeKnown: true, sccKnown: false, wantOpen: true,
		},
		{
			name:     "unknown route is not invented",
			hasRoute: true, routeKnown: false, hasSCC: true, sccKnown: true,
			wantOpen: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			route, openShift := resolveCapabilities(tt.hasRoute, tt.routeKnown, tt.hasSCC, tt.sccKnown)
			if route != tt.wantRoute || openShift != tt.wantOpen {
				t.Fatalf("resolveCapabilities() route=%v openShift=%v, want %v/%v",
					route, openShift, tt.wantRoute, tt.wantOpen)
			}
		})
	}
}

func TestDetectAPI(t *testing.T) {
	routeGV := schema.GroupVersion{Group: "route.openshift.io", Version: "v1"}
	routeGK := schema.GroupKind{Group: routeGV.Group, Kind: "Route"}
	routeGVK := schema.GroupVersionKind{
		Group: routeGV.Group, Version: routeGV.Version, Kind: "Route",
	}
	mapper := apimeta.NewDefaultRESTMapper([]schema.GroupVersion{routeGV})
	mapper.Add(routeGVK, apimeta.RESTScopeRoot)
	if present, known := detectAPI(mapper, routeGK); !present || !known {
		t.Fatalf("detectAPI(route) = present=%v known=%v, want true/true", present, known)
	}
	sccGK := schema.GroupKind{
		Group: "security.openshift.io", Kind: "SecurityContextConstraints",
	}
	if present, known := detectAPI(mapper, sccGK); present || !known {
		t.Fatalf("detectAPI(absent) = present=%v known=%v, want false/true", present, known)
	}
}
