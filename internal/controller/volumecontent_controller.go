/*
Copyright 2026 VolumeContent contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
	"github.com/sorend/volumecontent-operator/internal/content"
	"github.com/sorend/volumecontent-operator/internal/executor"
	"github.com/sorend/volumecontent-operator/internal/source"
)

// VolumeContentReconciler reconciles a VolumeContent object
type VolumeContentReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// APIReader avoids cache lag when checking workers and acquiring PVC ownership.
	APIReader   client.Reader
	Recorder    events.EventRecorder
	WorkerImage string
}

const finalizer = "content.storage.example.io/stop-workers"
const maxAttempts int32 = 4

// +kubebuilder:rbac:groups=content.storage.example.io,resources=volumecontents,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=content.storage.example.io,resources=volumecontents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=content.storage.example.io,resources=volumecontents/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete

// Reconcile records an attempt before creating its deterministic Job. Terminal
// results are recorded before deletion, and old worker pods must stop before a
// replacement can start. Only a JobComplete condition constitutes success.
func (r *VolumeContentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	vc := &contentv1alpha1.VolumeContent{}
	if err := r.reader().Get(ctx, req.NamespacedName, vc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	jobs := &batchv1.JobList{}
	if err := r.reader().List(ctx, jobs, client.InNamespace(vc.Namespace), client.MatchingLabels{executor.OwnerLabel: string(vc.UID)}); err != nil {
		return ctrl.Result{}, err
	}
	pods := &corev1.PodList{}
	if err := r.reader().List(ctx, pods, client.InNamespace(vc.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	if !vc.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, vc, jobs.Items, pods.Items)
	}
	if controllerutil.AddFinalizer(vc, finalizer) {
		return ctrl.Result{RequeueAfter: time.Millisecond}, r.Update(ctx, vc)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	pvcErr := r.reader().Get(ctx, types.NamespacedName{Namespace: vc.Namespace, Name: vc.Spec.Target.ClaimName}, pvc)
	if pvcErr != nil && !apierrors.IsNotFound(pvcErr) {
		return ctrl.Result{}, pvcErr
	}
	available := pvcErr == nil && vc.Status.LastAppliedIdentity != "" && vc.Status.LastAppliedPVCUID == string(pvc.UID)
	desired := content.Identity(vc, string(pvc.UID), r.WorkerImage)
	active := findActiveJob(vc, jobs.Items)
	if active != nil {
		if !active.DeletionTimestamp.IsZero() || (terminal(active) && workersRunning(pods.Items, vc.UID, active.Name)) {
			return r.report(ctx, vc, false, available, true, false, "WaitingForWorkers", "Waiting for worker pods to stop", 5*time.Second)
		}
		if terminal(active) {
			return r.complete(ctx, vc, active, desired, string(pvc.UID), available)
		}
		return r.report(ctx, vc, false, available, true, false, "SynchronizationRunning", "Synchronization Job is pending or running: "+active.Name, 10*time.Second)
	}
	// Clean up recorded terminal Jobs before starting another attempt. Do not
	// attach TTL: completion must not disappear before status has been persisted.
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if !metav1.IsControlledBy(job, vc) {
			continue
		}
		// Keep the final failed attempt for troubleshooting until a different
		// identity is requested (or the VolumeContent is deleted).
		if jobCondition(job, batchv1.JobFailed) && vc.Status.Attempts >= maxAttempts && job.Annotations[executor.IdentityAnnotation] == desired {
			continue
		}
		if err := r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationForeground)); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	if workersRunning(pods.Items, vc.UID, "") {
		return r.report(ctx, vc, false, available, true, false, "WaitingForWorkers", "Previous worker pods have not stopped", 5*time.Second)
	}
	return r.reconcileDesired(ctx, vc, pvc, pvcErr, desired, available, pods.Items)
}

func (r *VolumeContentReconciler) reconcileDesired(ctx context.Context, vc *contentv1alpha1.VolumeContent, pvc *corev1.PersistentVolumeClaim, pvcErr error, desired string, available bool, pods []corev1.Pod) (ctrl.Result, error) {
	if vc.Spec.Suspend {
		return r.report(ctx, vc, false, available, false, false, "Suspended", "New synchronization Jobs are suspended", 0)
	}
	if err := validate(vc); err != nil {
		return r.report(ctx, vc, false, available, false, true, "InvalidSpec", err.Error(), 0)
	}
	if pvcErr != nil {
		return r.report(ctx, vc, false, false, false, true, "PVCNotFound", "Target PVC does not exist", 30*time.Second)
	}
	if !pvc.DeletionTimestamp.IsZero() {
		return r.report(ctx, vc, false, false, false, true, "PVCDeleting", "Target PVC is being deleted", 10*time.Second)
	}
	if pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock {
		return r.report(ctx, vc, false, false, false, true, "UnsupportedVolume", "Target PVC must use Filesystem volume mode", 0)
	}
	if r.WorkerImage == "" {
		return r.report(ctx, vc, false, available, false, true, "WorkerImageMissing", "Controller requires --worker-image", 0)
	}
	if ok, err := r.reservePVC(ctx, vc, pvc, pods); err != nil {
		return ctrl.Result{}, err
	} else if !ok {
		return r.report(ctx, vc, false, available, false, true, "PVCAlreadyManaged", "MVP permits only one VolumeContent per PVC", 30*time.Second)
	}
	if vc.Status.LastAppliedIdentity == desired {
		vc.Status.ActiveJob = nil
		return r.report(ctx, vc, true, true, false, false, "ContentApplied", "Desired content has been published", 0)
	}
	if vc.Status.AttemptedIdentity != desired {
		vc.Status.AttemptedIdentity = desired
		vc.Status.Attempts = 0
		vc.Status.NextRetryTime = nil
		vc.Status.ActiveJob = nil
	}
	if vc.Status.Attempts >= maxAttempts && vc.Status.ActiveJob == nil {
		return r.report(ctx, vc, false, available, false, true, "RetryLimitExceeded", "Synchronization failed after four attempts; change spec or reconcile-request annotation to retry", 0)
	}
	if vc.Status.NextRetryTime != nil && time.Now().Before(vc.Status.NextRetryTime.Time) {
		return r.report(ctx, vc, false, available, true, false, "RetryPending", "Waiting before retrying synchronization", time.Until(vc.Status.NextRetryTime.Time))
	}
	node, err := executor.Node(pvc, pods)
	if err != nil {
		return r.report(ctx, vc, false, available, false, true, "SchedulingConflict", err.Error(), 30*time.Second)
	}
	if vc.Status.ActiveJob == nil {
		vc.Status.Attempts++
		vc.Status.ActiveJob = &contentv1alpha1.JobReference{Name: executor.JobName(string(vc.UID), desired, vc.Status.Attempts)}
		vc.Status.LastAttemptedRevision = vc.Spec.Source.Git.Revision
		vc.Status.NextRetryTime = nil
		// Persist the attempt before submitting the Job. A crash can recreate it.
		if _, err := r.report(ctx, vc, false, available, true, false, "SynchronizationPending", "Preparing synchronization Job", 0); err != nil {
			return ctrl.Result{}, err
		}
	}
	job := executor.Job(vc, pvc, desired, r.WorkerImage, node, vc.Status.Attempts)
	if err := controllerutil.SetControllerReference(vc, job, r.Scheme); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return ctrl.Result{}, err
	}
	r.event(vc, corev1.EventTypeNormal, "SynchronizationStarted", "Started synchronization Job "+job.Name)
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

// Recover a Job if a controller stopped immediately after creating it.
func findActiveJob(vc *contentv1alpha1.VolumeContent, jobs []batchv1.Job) *batchv1.Job {
	for i := range jobs {
		job := &jobs[i]
		if !metav1.IsControlledBy(job, vc) {
			continue
		}
		if vc.Status.ActiveJob != nil && vc.Status.ActiveJob.Name == job.Name {
			return job
		}
		if !terminal(job) {
			vc.Status.ActiveJob = &contentv1alpha1.JobReference{Name: job.Name}
			vc.Status.AttemptedIdentity = job.Annotations[executor.IdentityAnnotation]
			attempt, _ := strconv.Atoi(job.Annotations[executor.AttemptAnnotation])
			vc.Status.Attempts = int32(attempt)
			return job
		}
	}
	return nil
}

func (r *VolumeContentReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func validate(vc *contentv1alpha1.VolumeContent) error {
	if err := source.ValidateRepository(vc.Spec.Source.Git.Repository); err != nil {
		return err
	}
	if !content.CommitPattern.MatchString(vc.Spec.Source.Git.Revision) {
		return fmt.Errorf("revision must be a full lowercase 40-character commit SHA")
	}
	if _, err := content.CleanPath(vc.Spec.Source.Git.Path, false); err != nil {
		return err
	}
	if _, err := content.CleanPath(vc.Spec.Target.Path, true); err != nil {
		return err
	}
	if vc.Spec.Target.ClaimName == "" {
		return fmt.Errorf("claimName is required")
	}
	if len(validation.IsDNS1123Subdomain(vc.Spec.Target.ClaimName)) != 0 {
		return fmt.Errorf("claimName must be a valid Kubernetes resource name")
	}
	if secret := vc.Spec.Source.Git.SecretRef; secret != nil && len(validation.IsDNS1123Subdomain(secret.Name)) != 0 {
		return fmt.Errorf("secretRef.name must be a valid Kubernetes resource name")
	}
	if vc.Spec.Strategy.Type != "" && vc.Spec.Strategy.Type != "Revisioned" {
		return fmt.Errorf("only Revisioned strategy is supported")
	}
	if vc.Spec.Mode != "" && vc.Spec.Mode != "OnChange" {
		return fmt.Errorf("only OnChange mode is supported")
	}
	if retain := content.Retention(vc.Spec.Strategy); retain < 1 || retain > 100 {
		return fmt.Errorf("retainRevisions must be between 1 and 100")
	}
	return nil
}

func terminal(job *batchv1.Job) bool {
	return jobCondition(job, batchv1.JobComplete) || jobCondition(job, batchv1.JobFailed)
}
func jobCondition(job *batchv1.Job, kind batchv1.JobConditionType) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Type == kind && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func workersRunning(pods []corev1.Pod, uid types.UID, job string) bool {
	for i := range pods {
		pod := &pods[i]
		if pod.Labels[executor.OwnerLabel] != string(uid) || executor.PodStopped(pod) {
			continue
		}
		if job == "" {
			return true
		}
		for _, ref := range pod.OwnerReferences {
			if ref.Kind == "Job" && ref.Name == job {
				return true
			}
		}
	}
	return false
}

func (r *VolumeContentReconciler) complete(ctx context.Context, vc *contentv1alpha1.VolumeContent, job *batchv1.Job, desired, pvcUID string, available bool) (ctrl.Result, error) {
	vc.Status.ActiveJob = nil
	vc.Status.LastAttemptedRevision = job.Annotations[executor.RevisionAnnotation]
	if jobCondition(job, batchv1.JobComplete) {
		vc.Status.LastAppliedIdentity = job.Annotations[executor.IdentityAnnotation]
		vc.Status.LastAppliedRevision = job.Annotations[executor.RevisionAnnotation]
		vc.Status.LastAppliedPVCUID = job.Annotations[executor.PVCUIDAnnotation]
		vc.Status.LastSyncTime = job.Status.CompletionTime
		if vc.Status.LastSyncTime == nil {
			now := metav1.Now()
			vc.Status.LastSyncTime = &now
		}
		vc.Status.NextRetryTime = nil
		r.event(vc, corev1.EventTypeNormal, "SynchronizationSucceeded", "Synchronization Job published revision "+vc.Status.LastAppliedRevision)
		// The next reconcile checks the current PVC UID, including replacement.
		return r.report(ctx, vc, vc.Status.LastAppliedIdentity == desired && !vc.Spec.Suspend, vc.Status.LastAppliedPVCUID == pvcUID && pvcUID != "", false, false, "SynchronizationSucceeded", "Synchronization Job completed", time.Millisecond)
	}
	delay := 15 * time.Second * time.Duration(1<<max(0, vc.Status.Attempts-1))
	next := metav1.NewTime(time.Now().Add(delay))
	vc.Status.NextRetryTime = &next
	r.event(vc, corev1.EventTypeWarning, "SynchronizationFailed", "Synchronization Job failed; inspect worker logs: "+job.Name)
	return r.report(ctx, vc, false, available, vc.Status.Attempts < maxAttempts, vc.Status.Attempts >= maxAttempts, "SynchronizationFailed", "Synchronization Job failed: "+job.Name, time.Millisecond)
}

func (r *VolumeContentReconciler) report(ctx context.Context, vc *contentv1alpha1.VolumeContent, ready, available, reconciling, stalled bool, reason, message string, after time.Duration) (ctrl.Result, error) {
	latest := &contentv1alpha1.VolumeContent{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(vc), latest); err != nil {
		return ctrl.Result{}, err
	}
	// Never mark a spec/annotation newer than the one we reconciled as observed.
	if latest.ResourceVersion != vc.ResourceVersion {
		return ctrl.Result{RequeueAfter: time.Millisecond}, apierrors.NewConflict(contentv1alpha1.GroupVersion.WithResource("volumecontents").GroupResource(), vc.Name, fmt.Errorf("resource changed during reconciliation"))
	}
	vc.Status.ObservedGeneration = vc.Generation
	for kind, value := range map[string]bool{"Ready": ready, "Available": available, "Reconciling": reconciling, "Stalled": stalled} {
		status := metav1.ConditionFalse
		if value {
			status = metav1.ConditionTrue
		}
		meta.SetStatusCondition(&vc.Status.Conditions, metav1.Condition{Type: kind, Status: status, Reason: reason, Message: message, ObservedGeneration: vc.Generation})
	}
	if reflect.DeepEqual(latest.Status, vc.Status) {
		return ctrl.Result{RequeueAfter: after}, nil
	}
	err := r.Status().Patch(ctx, vc, client.MergeFromWithOptions(latest, client.MergeFromWithOptimisticLock{}))
	return ctrl.Result{RequeueAfter: after}, err
}

// reservePVC uses Kubernetes optimistic concurrency as an exclusive reservation.
// Stale reservations may be reclaimed only after their resource and workers stop.
func (r *VolumeContentReconciler) reservePVC(ctx context.Context, vc *contentv1alpha1.VolumeContent, pvc *corev1.PersistentVolumeClaim, pods []corev1.Pod) (bool, error) {
	owner := pvc.Annotations[executor.ClaimOwnerAnnotation]
	if owner == string(vc.UID) {
		return true, nil
	}
	if owner != "" {
		resources := &contentv1alpha1.VolumeContentList{}
		if err := r.reader().List(ctx, resources, client.InNamespace(vc.Namespace)); err != nil {
			return false, err
		}
		for _, other := range resources.Items {
			if string(other.UID) == owner {
				return false, nil
			}
		}
		if workersRunning(pods, types.UID(owner), "") {
			return false, nil
		}
		oldJobs := &batchv1.JobList{}
		if err := r.reader().List(ctx, oldJobs, client.InNamespace(vc.Namespace), client.MatchingLabels{executor.OwnerLabel: owner}); err != nil {
			return false, err
		}
		if len(oldJobs.Items) != 0 {
			return false, nil
		}
	}
	if pvc.Annotations == nil {
		pvc.Annotations = map[string]string{}
	}
	pvc.Annotations[executor.ClaimOwnerAnnotation] = string(vc.UID)
	return true, r.Update(ctx, pvc)
}

func (r *VolumeContentReconciler) finalize(ctx context.Context, vc *contentv1alpha1.VolumeContent, jobs []batchv1.Job, pods []corev1.Pod) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(vc, finalizer) {
		return ctrl.Result{}, nil
	}
	for i := range jobs {
		if !metav1.IsControlledBy(&jobs[i], vc) {
			continue
		}
		if err := r.Delete(ctx, &jobs[i], client.PropagationPolicy(metav1.DeletePropagationForeground)); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	for i := range pods {
		if pods[i].Labels[executor.OwnerLabel] != string(vc.UID) {
			continue
		}
		if err := r.Delete(ctx, &pods[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	if len(jobs) != 0 || workersRunning(pods, vc.UID, "") {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	pvc := &corev1.PersistentVolumeClaim{}
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: vc.Namespace, Name: vc.Spec.Target.ClaimName}, pvc)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err == nil && pvc.Annotations[executor.ClaimOwnerAnnotation] == string(vc.UID) {
		delete(pvc.Annotations, executor.ClaimOwnerAnnotation)
		if err := r.Update(ctx, pvc); err != nil {
			return ctrl.Result{}, err
		}
	}
	controllerutil.RemoveFinalizer(vc, finalizer)
	return ctrl.Result{}, r.Update(ctx, vc)
}

func (r *VolumeContentReconciler) event(vc *contentv1alpha1.VolumeContent, kind, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Eventf(vc, nil, kind, reason, "Reconcile", "%s", message)
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *VolumeContentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorder("volumecontent")
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&contentv1alpha1.VolumeContent{}).
		Owns(&batchv1.Job{}).
		Watches(&corev1.PersistentVolumeClaim{}, handler.EnqueueRequestsFromMapFunc(r.requestsForStorage)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.requestsForStorage)).
		Named("volumecontent").
		Complete(r)
}

func (r *VolumeContentReconciler) requestsForStorage(ctx context.Context, object client.Object) []reconcile.Request {
	resources := &contentv1alpha1.VolumeContentList{}
	if err := r.List(ctx, resources, client.InNamespace(object.GetNamespace())); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for _, vc := range resources.Items {
		matches := object.GetName() == vc.Spec.Target.ClaimName
		if pod, ok := object.(*corev1.Pod); ok {
			matches = executor.ReferencesPVC(pod, vc.Spec.Target.ClaimName)
		}
		if matches {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&vc)})
		}
	}
	return requests
}
