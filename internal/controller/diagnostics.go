package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/manifests"
	"github.com/ansible/apme-operator/internal/manifests/postgres"
	"github.com/ansible/apme-operator/internal/resolve"
)

func postgresSelector(d resolve.Desired) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "apme",
		"app.kubernetes.io/instance":   d.Name,
		"app.kubernetes.io/managed-by": "apme-operator",
		"app.kubernetes.io/component":  "postgres",
	}
}

// pvcIssue reports Pending/Lost/deleting operator-owned PVCs with an actionable message.
func (r *ApmeReconciler) pvcIssue(ctx context.Context, d resolve.Desired) (string, string) {
	names := []string{manifests.SessionsPVC(d).Name, manifests.ProxyCachePVC(d).Name}
	if d.Abbenay && d.AbbenayPersist {
		names = append(names, manifests.AbbenayPVC(d).Name)
	}
	if d.DatabaseMode == apmev1alpha1.DatabaseManaged {
		names = append(names, postgres.DataPVCName(d))
	}
	for _, name := range names {
		pvc := &corev1.PersistentVolumeClaim{}
		err := r.reader().Get(ctx, types.NamespacedName{Name: name, Namespace: d.Namespace}, pvc)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Sprintf("unable to read PVC %q: %v", name, err), "StorageError"
		}
		if !pvc.DeletionTimestamp.IsZero() {
			return fmt.Sprintf("PVC %q is being deleted", name), "StoragePending"
		}
		switch pvc.Status.Phase {
		case corev1.ClaimPending:
			return fmt.Sprintf("PVC %q is Pending; waiting for a StorageClass/volume to bind (configure storage.sessions.storageClass, storage.proxyCache.storageClass, database.postgres.storage.storageClass, or a default StorageClass)", name), "StoragePending"
		case corev1.ClaimLost:
			return fmt.Sprintf("PVC %q is Lost; its backing volume is unavailable", name), "StorageLost"
		}
	}
	return "", ""
}

// workloadIssue inspects pods and warning events for a selector and returns an
// actionable diagnostic when a pod cannot start, is unschedulable, or crashes.
func (r *ApmeReconciler) workloadIssue(ctx context.Context, namespace string, selector map[string]string) (string, bool, string) {
	if len(selector) == 0 {
		return "", false, ""
	}
	pods := &corev1.PodList{}
	if err := r.reader().List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels(selector)); err != nil {
		return "", false, ""
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !pod.DeletionTimestamp.IsZero() {
			continue
		}
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
				detail := condition.Reason
				if condition.Message != "" {
					detail += ": " + condition.Message
				}
				return fmt.Sprintf("pod %q is unschedulable: %s", pod.Name, detail), false, reasonWorkload
			}
		}
		statuses := append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...)
		statuses = append(statuses, pod.Status.ContainerStatuses...)
		for _, cs := range statuses {
			if w := cs.State.Waiting; w != nil {
				if (w.Reason == "ContainerCreating" || w.Reason == "PodInitializing") && w.Message == "" {
					continue
				}
				imagePull := w.Reason == "ErrImagePull" || w.Reason == "ImagePullBackOff" || w.Reason == "InvalidImageName" || w.Reason == "ErrImageNeverPull"
				detail := w.Reason
				if w.Message != "" {
					detail += ": " + w.Message
				}
				if imagePull {
					img := containerImage(pod, cs.Name)
					if img == "" {
						img = cs.Image
					}
					return fmt.Sprintf("container %q in pod %q: %s: %s", cs.Name, pod.Name, detail, img), true, reasonImagePull
				}
				return fmt.Sprintf("container %q in pod %q: %s", cs.Name, pod.Name, detail), false, reasonWorkload
			}
			if t := cs.State.Terminated; t != nil && t.Reason != "Completed" {
				detail := t.Reason
				if t.Message != "" {
					detail += ": " + t.Message
				}
				return fmt.Sprintf("container %q in pod %q terminated (exit code %d): %s", cs.Name, pod.Name, t.ExitCode, detail), false, reasonWorkload
			}
		}
		if msg := r.podEventIssue(ctx, pod); msg != "" {
			return msg, false, reasonWorkload
		}
	}
	return "", false, ""
}

func (r *ApmeReconciler) podEventIssue(ctx context.Context, pod *corev1.Pod) string {
	events := &corev1.EventList{}
	if err := r.reader().List(ctx, events, client.InNamespace(pod.Namespace),
		client.MatchingFields{"involvedObject.name": pod.Name, "involvedObject.kind": "Pod"}); err != nil {
		return ""
	}
	sort.Slice(events.Items, func(i, j int) bool {
		return eventTime(events.Items[i]).After(eventTime(events.Items[j]))
	})
	for i := range events.Items {
		ev := &events.Items[i]
		if ev.InvolvedObject.Name != pod.Name {
			continue
		}
		if ev.InvolvedObject.Kind != "" && ev.InvolvedObject.Kind != "Pod" {
			continue
		}
		if pod.UID != "" && ev.InvolvedObject.UID != "" && ev.InvolvedObject.UID != pod.UID {
			continue
		}
		if !pod.CreationTimestamp.IsZero() && eventTime(*ev).Before(pod.CreationTimestamp.Time) {
			continue
		}
		if ev.Type != corev1.EventTypeWarning && !isActionableEventReason(ev.Reason) {
			continue
		}
		if ev.Message == "" {
			continue
		}
		return fmt.Sprintf("pod %q event %s: %s", pod.Name, ev.Reason, ev.Message)
	}
	return ""
}

func eventTime(ev corev1.Event) time.Time {
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time
	}
	if !ev.EventTime.IsZero() {
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}

func isActionableEventReason(reason string) bool {
	switch reason {
	case "FailedMount", "FailedAttachVolume", "FailedScheduling", "FailedCreate", "FailedSync", "FailedCreatePodSandBox", "Failed", "BackOff":
		return true
	default:
		return false
	}
}

// ingressStatus reports whether the managed Ingress has been served by an
// Ingress controller (LoadBalancer/address populated) and returns details.
func (r *ApmeReconciler) ingressStatus(ctx context.Context, d resolve.Desired) (bool, string) {
	expected := manifests.Ingress(d)
	ing := &networkingv1.Ingress{}
	if err := r.reader().Get(ctx, types.NamespacedName{Name: expected.Name, Namespace: expected.Namespace}, ing); err != nil {
		if apierrors.IsNotFound(err) {
			return false, fmt.Sprintf("Ingress %q not found yet", expected.Name)
		}
		return false, fmt.Sprintf("unable to read Ingress %q: %v", expected.Name, err)
	}
	if !ing.DeletionTimestamp.IsZero() {
		return false, fmt.Sprintf("Ingress %q is being deleted", ing.Name)
	}
	for _, lb := range ing.Status.LoadBalancer.Ingress {
		if lb.IP != "" || lb.Hostname != "" {
			return true, "ingress admitted"
		}
	}
	return false, fmt.Sprintf("Ingress %q is not served yet (no load balancer address); ensure an Ingress controller and a matching className or default IngressClass are configured", ing.Name)
}

func replicaFailureMessage(dep *appsv1.Deployment) string {
	for _, condition := range dep.Status.Conditions {
		if condition.Type != appsv1.DeploymentReplicaFailure || condition.Status != corev1.ConditionTrue {
			continue
		}
		detail := condition.Reason
		if condition.Message != "" {
			if detail != "" {
				detail += ": "
			}
			detail += condition.Message
		}
		if strings.TrimSpace(detail) == "" {
			detail = "deployment replica failure"
		}
		return fmt.Sprintf("deployment %q: %s", dep.Name, detail)
	}
	return ""
}
