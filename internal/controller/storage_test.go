package controller

import (
	"context"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apmev1alpha1 "github.com/ansible/apme-operator/api/v1alpha1"
	"github.com/ansible/apme-operator/internal/resolve"
)

func setEnvForTest(key, value string) {
	old, ok := os.LookupEnv(key)
	Expect(os.Setenv(key, value)).To(Succeed())
	DeferCleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func expectStorage(pvc *corev1.PersistentVolumeClaim, want string) {
	GinkgoHelper()
	got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	expected := resource.MustParse(want)
	Expect(got.Cmp(expected)).To(Equal(0), "storage request = %s, want %s", got.String(), want)
}

func createExpandableStorageClass(name string) {
	GinkgoHelper()
	allowed := true
	sc := &storagev1.StorageClass{
		ObjectMeta:           metav1.ObjectMeta{Name: name},
		Provisioner:          "example.com/test-provisioner",
		AllowVolumeExpansion: &allowed,
	}
	Expect(k8sClient.Create(ctx, sc)).To(Succeed())
	DeferCleanup(func() { _ = k8sClient.Delete(ctx, sc) })
}

func bindPVC(pvc *corev1.PersistentVolumeClaim) {
	GinkgoHelper()
	pvc.Status.Phase = corev1.ClaimBound
	Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
}

func statusCondition(cr *apmev1alpha1.Apme, typ string) *metav1.Condition {
	for i := range cr.Status.Conditions {
		if cr.Status.Conditions[i].Type == typ {
			return &cr.Status.Conditions[i]
		}
	}
	return nil
}

var _ = Describe("CR validation and storage changes", func() {
	ctx := context.Background()

	It("rejects metadata names that cannot produce valid derived Service names and labels", func() {
		cases := []struct {
			name       string
			wantSubstr []string
		}{
			{name: strings.Repeat("a", 60), wantSubstr: []string{"metadata.name", "at most 43 characters"}},
			{name: strings.Repeat("a", 70), wantSubstr: []string{"metadata.name", "at most 43 characters"}},
			{name: "apme.dotted", wantSubstr: []string{"metadata.name", "without dots"}},
		}
		for _, tc := range cases {
			nn := types.NamespacedName{Name: tc.name, Namespace: "default"}
			cr := &apmev1alpha1.Apme{ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace}}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			r := newReconciler()
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
			Expect(err).To(HaveOccurred(), tc.name)
			for _, want := range tc.wantSubstr {
				Expect(err.Error()).To(ContainSubstring(want))
			}
			got := &apmev1alpha1.Apme{}
			Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
			ready := statusCondition(got, "Ready")
			Expect(ready).NotTo(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Message).To(ContainSubstring("metadata.name"))
			degraded := statusCondition(got, "Degraded")
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.Status).To(Equal(metav1.ConditionTrue))
		}
	})

	It("normalizes registry trailing slashes and rejects malformed registries", func() {
		setEnvForTest(resolve.APMEAllowedRegistriesEnv, "quay.io/ansible,quay.io/sclorg")

		nn := types.NamespacedName{Name: "apme-registry-slash", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Image:    apmev1alpha1.ImageSpec{Registry: "quay.io/ansible/"},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-registry-slash.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(containerByName(dep, "engine").Image).To(Equal("quay.io/ansible/apme-engine:2026.12.2"))

		badName := types.NamespacedName{Name: "apme-registry-bad", Namespace: "default"}
		bad := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: badName.Name, Namespace: badName.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Image:    apmev1alpha1.ImageSpec{Registry: "quay.io//ansible"},
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-registry-bad.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, bad)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: badName})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spec.image.registry"))
		Expect(err.Error()).To(ContainSubstring("empty path component"))
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, badName, got)).To(Succeed())
		Expect(statusCondition(got, "Ready")).NotTo(BeNil())
		Expect(statusCondition(got, "Ready").Status).To(Equal(metav1.ConditionFalse))
	})

	It("validates only enabled or used component images", func() {
		setEnvForTest(resolve.APMEAllowedRegistriesEnv, "quay.io/ansible,quay.io/sclorg")
		ext := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "unused-images-db", Namespace: "default"},
			StringData: map[string]string{"database-url": "postgresql+asyncpg://apme:x@db:5432/apme"},
		}
		Expect(k8sClient.Create(ctx, ext)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, ext) })

		nn := types.NamespacedName{Name: "apme-unused-images", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-unused-images.example.com"},
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: false, Image: "disallowed.example.com/abbenay:1"},
				Database: apmev1alpha1.DatabaseSpec{
					ConnectionSecretRef: apmev1alpha1.SecretKeyRef{Name: "unused-images-db"},
					Postgres:            apmev1alpha1.PostgresSpec{Image: "disallowed.example.com/postgres:1"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, nn, dep)).To(Succeed())
		Expect(hasContainer(dep, "abbenay")).To(BeFalse())

		enabledName := types.NamespacedName{Name: "apme-enabled-bad-image", Namespace: "default"}
		enabled := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: enabledName.Name, Namespace: enabledName.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-enabled-bad-image.example.com"},
				Abbenay:  apmev1alpha1.AbbenaySpec{Enabled: true, Image: "disallowed.example.com/abbenay:1"},
			},
		}
		Expect(k8sClient.Create(ctx, enabled)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: enabledName})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spec.abbenay.image"))
	})

	It("expands standalone PVCs and rejects shrink and storageClass changes", func() {
		createExpandableStorageClass("standard-expand")
		nn := types.NamespacedName{Name: "apme-pvc-storage", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-pvc-storage.example.com"},
				Storage: apmev1alpha1.StorageSpec{
					Sessions: apmev1alpha1.PVCSpec{Size: resource.MustParse("1Gi"), StorageClass: "standard-expand"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		pvcKey := types.NamespacedName{Name: nn.Name + "-sessions", Namespace: nn.Namespace}
		pvc := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "1Gi")
		bindPVC(pvc)

		By("expanding the sessions PVC in place")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Storage.Sessions.Size = resource.MustParse("2Gi")
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "2Gi")

		By("rejecting a shrink with a clear status error")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Storage.Sessions.Size = resource.MustParse("1Gi")
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("persistentvolumeclaim"))
		Expect(err.Error()).To(ContainSubstring("cannot be decreased"))
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "2Gi")
		got := &apmev1alpha1.Apme{}
		Expect(k8sClient.Get(ctx, nn, got)).To(Succeed())
		Expect(statusCondition(got, "Ready").Status).To(Equal(metav1.ConditionFalse))
		Expect(statusCondition(got, "Ready").Message).To(ContainSubstring("cannot be decreased"))

		By("rejecting a storageClass change")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Storage.Sessions.Size = resource.MustParse("2Gi")
		cr.Spec.Storage.Sessions.StorageClass = "fast"
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("storageClassName is immutable"))
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "2Gi")
		Expect(pvc.Spec.StorageClassName).NotTo(BeNil())
		Expect(*pvc.Spec.StorageClassName).To(Equal("standard-expand"))
	})

	It("expands the managed Postgres data PVC without immutable StatefulSet failures", func() {
		createExpandableStorageClass("postgres-expand")
		nn := types.NamespacedName{Name: "apme-pg-storage", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-pg-storage.example.com"},
				Database: apmev1alpha1.DatabaseSpec{
					Postgres: apmev1alpha1.PostgresSpec{
						Storage: apmev1alpha1.PVCSpec{Size: resource.MustParse("1Gi"), StorageClass: "postgres-expand"},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		stsKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(sts.Spec.VolumeClaimTemplates).To(HaveLen(1))
		gotSize := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
		Expect(gotSize.String()).To(Equal("1Gi"))
		originalUID := sts.UID

		pvcKey := types.NamespacedName{Name: "data-" + stsKey.Name + "-0", Namespace: nn.Namespace}
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcKey.Name, Namespace: pvcKey.Namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		sc := "postgres-expand"
		pvc.Spec.StorageClassName = &sc
		Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, pvc) })
		bindPVC(pvc)

		By("expanding the retained data PVC while keeping the immutable template stable")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.Postgres.Storage.Size = resource.MustParse("2Gi")
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "2Gi")
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(sts.UID).To(Equal(originalUID), "StatefulSet must not be recreated when the data PVC is expanded in place")
		gotSize = sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
		Expect(gotSize.String()).To(Equal("1Gi"))
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(sts.UID).To(Equal(originalUID))

		By("rejecting a shrink with a clear error instead of an immutable-field loop")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.Postgres.Storage.Size = resource.MustParse("1Gi")
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cannot be decreased"))
		Expect(err.Error()).To(ContainSubstring("storage size"))
		Expect(k8sClient.Get(ctx, pvcKey, pvc)).To(Succeed())
		expectStorage(pvc, "2Gi")

		By("rejecting a storageClass change")
		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.Postgres.Storage.Size = resource.MustParse("2Gi")
		cr.Spec.Database.Postgres.Storage.StorageClass = "fast"
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("storageClassName is immutable"))
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		Expect(sts.Spec.VolumeClaimTemplates[0].Spec.StorageClassName).NotTo(BeNil())
		Expect(*sts.Spec.VolumeClaimTemplates[0].Spec.StorageClassName).To(Equal("postgres-expand"))
	})

	It("recreates the managed Postgres StatefulSet for a template resize when no data PVC exists", func() {
		nn := types.NamespacedName{Name: "apme-pg-recreate", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-pg-recreate.example.com"},
				Database: apmev1alpha1.DatabaseSpec{
					Postgres: apmev1alpha1.PostgresSpec{
						Storage: apmev1alpha1.PVCSpec{Size: resource.MustParse("1Gi"), StorageClass: "postgres-expand"},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)

		stsKey := types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		pvcKey := types.NamespacedName{Name: "data-" + stsKey.Name + "-0", Namespace: nn.Namespace}
		err := k8sClient.Get(ctx, pvcKey, &corev1.PersistentVolumeClaim{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Database.Postgres.Storage.Size = resource.MustParse("2Gi")
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: nn})
		if err != nil {
			Expect(err.Error()).To(ContainSubstring("waiting for StatefulSet"))
			reconcileN(ctx, r, nn, 1)
		}
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, stsKey, sts)).To(Succeed())
		gotSize := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
		Expect(gotSize.String()).To(Equal("2Gi"))
	})

	It("propagates spec.image.pullPolicy to managed Postgres containers", func() {
		nn := types.NamespacedName{Name: "apme-pg-pull", Namespace: "default"}
		cr := &apmev1alpha1.Apme{
			ObjectMeta: metav1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
			Spec: apmev1alpha1.ApmeSpec{
				Exposure: apmev1alpha1.ExposureSpec{UIBaseURL: "http://apme-pg-pull.example.com"},
			},
		}
		Expect(k8sClient.Create(ctx, cr)).To(Succeed())
		r := newReconciler()
		reconcileN(ctx, r, nn, 2)
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		Expect(sts.Spec.Template.Spec.Containers[0].ImagePullPolicy).To(Equal(corev1.PullIfNotPresent))
		Expect(sts.Spec.Template.Spec.InitContainers[0].ImagePullPolicy).To(Equal(corev1.PullIfNotPresent))

		Expect(k8sClient.Get(ctx, nn, cr)).To(Succeed())
		cr.Spec.Image.PullPolicy = corev1.PullAlways
		Expect(k8sClient.Update(ctx, cr)).To(Succeed())
		reconcileN(ctx, r, nn, 1)
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nn.Name + "-postgres", Namespace: nn.Namespace}, sts)).To(Succeed())
		Expect(sts.Spec.Template.Spec.Containers[0].ImagePullPolicy).To(Equal(corev1.PullAlways))
		Expect(sts.Spec.Template.Spec.InitContainers[0].ImagePullPolicy).To(Equal(corev1.PullAlways))
	})
})
