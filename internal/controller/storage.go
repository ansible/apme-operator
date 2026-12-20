package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
)

func validatePVCStorage(kind, name string, existingSize, desiredSize corev1.ResourceList, existingSC, desiredSC *string) error {
	if desired := desiredSize[corev1.ResourceStorage]; !desired.IsZero() {
		if existing := existingSize[corev1.ResourceStorage]; desired.Cmp(existing) < 0 {
			return fmt.Errorf("%s %q storage size cannot be decreased from %s to %s; storage can only be expanded", kind, name, existing.String(), desired.String())
		}
	}
	if desiredSC != nil && (existingSC == nil || *desiredSC != *existingSC) {
		existing := "<unset>"
		if existingSC != nil {
			existing = *existingSC
		}
		return fmt.Errorf("%s %q spec.storageClassName is immutable: existing %q, requested %q; recreate the PVC to change the storage class", kind, name, existing, *desiredSC)
	}
	return nil
}

func (r *ApmeReconciler) applyPVC(ctx context.Context, owner *apmev1alpha1.Apme, desired *corev1.PersistentVolumeClaim) error {
	existing := &corev1.PersistentVolumeClaim{}
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		return r.apply(ctx, owner, desired)
	}
	if err != nil {
		return err
	}
	if err := validatePVCStorage("persistentvolumeclaim", existing.Name, existing.Spec.Resources.Requests, desired.Spec.Resources.Requests, existing.Spec.StorageClassName, desired.Spec.StorageClassName); err != nil {
		return err
	}
	if desired.Spec.StorageClassName == nil && existing.Spec.StorageClassName != nil {
		sc := *existing.Spec.StorageClassName
		desired.Spec.StorageClassName = &sc
	}
	return r.apply(ctx, owner, desired)
}

func (r *ApmeReconciler) applyStatefulSetStorage(ctx context.Context, owner *apmev1alpha1.Apme, desired *appsv1.StatefulSet) error {
	existing := &appsv1.StatefulSet{}
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		return r.apply(ctx, owner, desired)
	}
	if err != nil {
		return err
	}
	if len(existing.Spec.VolumeClaimTemplates) == 0 || len(desired.Spec.VolumeClaimTemplates) == 0 {
		return r.apply(ctx, owner, desired)
	}
	existingTM := existing.Spec.VolumeClaimTemplates[0]
	desiredTM := desired.Spec.VolumeClaimTemplates[0]
	if err := validatePVCStorage("statefulset volumeClaimTemplate", existing.Name, existingTM.Spec.Resources.Requests, desiredTM.Spec.Resources.Requests, existingTM.Spec.StorageClassName, desiredTM.Spec.StorageClassName); err != nil {
		return err
	}
	if desiredTM.Spec.StorageClassName == nil && existingTM.Spec.StorageClassName != nil {
		sc := *existingTM.Spec.StorageClassName
		desired.Spec.VolumeClaimTemplates[0].Spec.StorageClassName = &sc
	}
	templateName := existingTM.Name
	if templateName == "" {
		templateName = desiredTM.Name
	}
	pvc := &corev1.PersistentVolumeClaim{}
	// StatefulSet PVCs are named <volumeClaimTemplate>-<statefulset>-<ordinal>.
	pvcName := templateName + "-" + existing.Name + "-0"
	err = r.reader().Get(ctx, types.NamespacedName{Name: pvcName, Namespace: desired.Namespace}, pvc)
	if apierrors.IsNotFound(err) {
		desiredSize := desiredTM.Spec.Resources.Requests[corev1.ResourceStorage]
		existingSize := existingTM.Spec.Resources.Requests[corev1.ResourceStorage]
		if desiredSize.Cmp(existingSize) > 0 {
			return r.recreateStatefulSet(ctx, owner, existing, desired)
		}
		return r.apply(ctx, owner, desired)
	}
	if err != nil {
		return err
	}
	desiredTM = desired.Spec.VolumeClaimTemplates[0]
	if err := validatePVCStorage("persistentvolumeclaim", pvcName, pvc.Spec.Resources.Requests, desiredTM.Spec.Resources.Requests, pvc.Spec.StorageClassName, nil); err != nil {
		return err
	}
	if desiredTM.Spec.StorageClassName != nil && pvc.Spec.StorageClassName != nil && *desiredTM.Spec.StorageClassName != *pvc.Spec.StorageClassName {
		return fmt.Errorf("persistentvolumeclaim %q spec.storageClassName is immutable: existing %q, requested %q; recreate the PVC to change the storage class", pvcName, *pvc.Spec.StorageClassName, *desiredTM.Spec.StorageClassName)
	}
	desiredSize := desiredTM.Spec.Resources.Requests[corev1.ResourceStorage]
	existingVCTSize := existingTM.Spec.Resources.Requests[corev1.ResourceStorage]
	pvcSize := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	if desiredSize.Cmp(pvcSize) > 0 {
		base := pvc.DeepCopy()
		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = desiredSize.DeepCopy()
		if err := r.Patch(ctx, pvc, client.MergeFrom(base)); err != nil {
			return fmt.Errorf("expand Postgres data PVC %q to %s: %w", pvcName, desiredSize.String(), err)
		}
	}
	if desiredSize.Cmp(existingVCTSize) > 0 {
		// The retained PVC is expanded in place; keep the immutable template
		// unchanged so subsequent reconciles do not fail SSA validation.
		desired.Spec.VolumeClaimTemplates[0] = *existingTM.DeepCopy()
	}
	return r.apply(ctx, owner, desired)
}

func (r *ApmeReconciler) recreateStatefulSet(ctx context.Context, owner *apmev1alpha1.Apme, existing, desired *appsv1.StatefulSet) error {
	if !metav1.IsControlledBy(existing, owner) {
		return fmt.Errorf("statefulset %q is not controlled by this Apme instance", existing.Name)
	}
	if err := r.Delete(ctx, existing); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	still := &appsv1.StatefulSet{}
	err := r.reader().Get(ctx, client.ObjectKeyFromObject(desired), still)
	if err == nil {
		return fmt.Errorf("waiting for StatefulSet %q to be deleted before applying the updated Postgres storage template", desired.Name)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	return r.apply(ctx, owner, desired)
}
