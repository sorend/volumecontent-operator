package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
	"github.com/sorend/volumecontent-operator/internal/content"
	"github.com/sorend/volumecontent-operator/internal/executor"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testResource() *contentv1alpha1.VolumeContent {
	return &contentv1alpha1.VolumeContent{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "default", UID: "vc-uid", Generation: 1}, Spec: contentv1alpha1.VolumeContentSpec{Source: contentv1alpha1.ContentSource{Git: contentv1alpha1.GitSource{Repository: "https://example.com/site.git", Revision: strings.Repeat("a", 40), Path: "public"}}, Target: contentv1alpha1.ContentTarget{ClaimName: "site", Path: "/site"}, Strategy: contentv1alpha1.RevisionStrategy{Type: "Revisioned", RetainRevisions: 2}}}
}

type harness struct {
	t   *testing.T
	r   *VolumeContentReconciler
	key types.NamespacedName
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{contentv1alpha1.AddToScheme, corev1.AddToScheme, batchv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "default", UID: "pvc-1"}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&contentv1alpha1.VolumeContent{}, &batchv1.Job{}).WithObjects(testResource(), pvc).Build()
	return &harness{t: t, r: &VolumeContentReconciler{Client: c, Scheme: scheme, WorkerImage: "worker:v1"}, key: types.NamespacedName{Name: "site", Namespace: "default"}}
}

func (h *harness) reconcile() {
	h.t.Helper()
	if _, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: h.key}); err != nil {
		h.t.Fatal(err)
	}
}
func (h *harness) vc() *contentv1alpha1.VolumeContent {
	h.t.Helper()
	v := &contentv1alpha1.VolumeContent{}
	if err := h.r.Get(context.Background(), h.key, v); err != nil {
		h.t.Fatal(err)
	}
	return v
}
func (h *harness) active() *batchv1.Job {
	h.t.Helper()
	v := h.vc()
	if v.Status.ActiveJob == nil {
		h.t.Fatal("no active Job")
	}
	job := &batchv1.Job{}
	if err := h.r.Get(context.Background(), types.NamespacedName{Name: v.Status.ActiveJob.Name, Namespace: h.key.Namespace}, job); err != nil {
		h.t.Fatal(err)
	}
	return job
}
func (h *harness) finish(success bool) {
	h.t.Helper()
	job := h.active()
	kind := batchv1.JobFailed
	if success {
		kind = batchv1.JobComplete
		now := metav1.Now()
		job.Status.CompletionTime = &now
	}
	job.Status.Conditions = []batchv1.JobCondition{{Type: kind, Status: corev1.ConditionTrue}}
	if err := h.r.Status().Update(context.Background(), job); err != nil {
		h.t.Fatal(err)
	}
	h.reconcile()
}
func (h *harness) update(mutate func(*contentv1alpha1.VolumeContent)) {
	h.t.Helper()
	v := h.vc()
	mutate(v)
	v.Generation++
	if err := h.r.Update(context.Background(), v); err != nil {
		h.t.Fatal(err)
	}
}
func (h *harness) assertCondition(kind string, want bool) {
	h.t.Helper()
	if got := meta.IsStatusConditionTrue(h.vc().Status.Conditions, kind); got != want {
		h.t.Fatalf("%s=%v want=%v, status=%+v", kind, got, want, h.vc().Status)
	}
}

func TestInitialSyncIdempotenceAndPVCReplacement(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	first := h.active()
	// A restarted controller must find the same deterministic Job.
	h.r = &VolumeContentReconciler{Client: h.r.Client, Scheme: h.r.Scheme, WorkerImage: "worker:v1"}
	h.reconcile()
	if h.active().Name != first.Name {
		t.Fatal("duplicate synchronization Job")
	}
	h.finish(true)
	h.reconcile()
	h.assertCondition("Ready", true)
	h.assertCondition("Available", true)
	h.reconcile()
	jobs := &batchv1.JobList{}
	if err := h.r.List(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatal("completed Job not cleaned up")
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := h.r.Get(context.Background(), h.key, pvc); err != nil {
		t.Fatal(err)
	}
	if err := h.r.Delete(context.Background(), pvc); err != nil {
		t.Fatal(err)
	}
	pvc.ResourceVersion = ""
	pvc.UID = "pvc-2"
	pvc.Annotations = nil
	if err := h.r.Create(context.Background(), pvc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.assertCondition("Ready", false)
	h.assertCondition("Available", false)
	if h.active().Name == first.Name {
		t.Fatal("PVC replacement skipped synchronization")
	}
}

func TestSequentialSpecUpdatesAndAvailability(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	first := h.active()
	h.update(func(v *contentv1alpha1.VolumeContent) { v.Spec.Source.Git.Revision = strings.Repeat("b", 40) })
	h.reconcile()
	if h.active().Name != first.Name {
		t.Fatal("old worker replaced before completion")
	}
	h.finish(true)
	h.assertCondition("Ready", false)
	h.assertCondition("Available", true)
	h.reconcile()
	if h.active().Name == first.Name {
		t.Fatal("new identity not synchronized")
	}
	h.finish(true)
	h.reconcile()
	h.assertCondition("Ready", true)
	// Changing the selected path at the same revision is a new content identity.
	h.update(func(v *contentv1alpha1.VolumeContent) { v.Spec.Source.Git.Path = "other" })
	h.reconcile()
	h.assertCondition("Ready", false)
	h.assertCondition("Available", true)
}

func TestBoundedRetryAndManualRequest(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	for attempt := int32(1); attempt <= maxAttempts; attempt++ {
		if h.vc().Status.Attempts != attempt {
			t.Fatalf("attempt=%d want=%d", h.vc().Status.Attempts, attempt)
		}
		h.finish(false)
		if h.vc().Status.LastAppliedIdentity != "" {
			t.Fatal("failed Job marked applied")
		}
		if attempt < maxAttempts {
			v := h.vc()
			past := metav1.NewTime(time.Now().Add(-time.Second))
			v.Status.NextRetryTime = &past
			if err := h.r.Status().Update(context.Background(), v); err != nil {
				t.Fatal(err)
			}
		}
		h.reconcile()
	}
	h.assertCondition("Stalled", true)
	h.assertCondition("Ready", false)
	if h.vc().Status.ActiveJob != nil {
		t.Fatal("unbounded retry")
	}
	jobs := &batchv1.JobList{}
	if err := h.r.List(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 {
		t.Fatal("final failed Job must be retained for troubleshooting")
	}
	h.update(func(v *contentv1alpha1.VolumeContent) {
		v.Annotations = map[string]string{contentv1alpha1.GroupVersion.Group + "/reconcile-request": "retry-1"}
	})
	h.reconcile()
	if h.vc().Status.Attempts != 1 {
		t.Fatal("manual request did not reset retry budget")
	}
}

func TestRetryWaitsForBackoff(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	h.finish(false)
	h.reconcile()
	h.reconcile()
	if h.vc().Status.Attempts != 1 || h.vc().Status.ActiveJob != nil {
		t.Fatal("retry ignored persisted backoff")
	}
	h.assertCondition("Reconciling", true)
}

func TestSuspensionFinishesActiveJob(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	h.update(func(v *contentv1alpha1.VolumeContent) { v.Spec.Suspend = true })
	h.reconcile()
	h.finish(true)
	h.reconcile()
	h.assertCondition("Ready", false)
	h.assertCondition("Available", true)
	h.update(func(v *contentv1alpha1.VolumeContent) { v.Spec.Suspend = false })
	h.reconcile()
	h.assertCondition("Ready", true)
}

func TestPVCReservation(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	other := testResource()
	other.Name = "other"
	other.UID = "other-uid"
	if err := h.r.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	key := types.NamespacedName{Name: "other", Namespace: "default"}
	for range 2 {
		if _, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.r.Get(context.Background(), key, other); err != nil {
		t.Fatal(err)
	}
	if !meta.IsStatusConditionTrue(other.Status.Conditions, "Stalled") || other.Status.ActiveJob != nil {
		t.Fatal("second writer allowed on PVC")
	}
}

func TestTerminalJobWaitsForWorkerPod(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	job := h.active()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "default", Labels: map[string]string{executor.OwnerLabel: "vc-uid"}, OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: job.Name, UID: job.UID}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if err := h.r.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	h.finish(true)
	if h.vc().Status.LastAppliedIdentity != "" {
		t.Fatal("recorded success before pod stopped")
	}
	if err := h.r.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.assertCondition("Ready", true)
}

func TestDeletionRetainsPVCAndWaitsForWorkers(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	vc := h.vc()
	if err := h.r.Delete(context.Background(), vc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.reconcile()
	pvc := &corev1.PersistentVolumeClaim{}
	if err := h.r.Get(context.Background(), h.key, pvc); err != nil {
		t.Fatal("PVC deleted", err)
	}
	if pvc.Annotations[executor.ClaimOwnerAnnotation] != "" {
		t.Fatal("PVC reservation not released")
	}
}

func TestDesiredIdentityNotConfusedWithCommit(t *testing.T) {
	h := newHarness(t)
	h.reconcile()
	h.reconcile()
	h.finish(true)
	h.reconcile()
	pvc := &corev1.PersistentVolumeClaim{}
	if err := h.r.Get(context.Background(), h.key, pvc); err != nil {
		t.Fatal(err)
	}
	v := h.vc()
	if v.Status.LastAppliedIdentity != content.Identity(v, string(pvc.UID), h.r.WorkerImage) {
		t.Fatal("wrong applied identity")
	}
}
