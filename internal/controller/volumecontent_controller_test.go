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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
)

var _ = Describe("VolumeContent Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName      = "test-resource"
			resourceNamespace = "default"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: resourceNamespace,
		}
		volumecontent := &contentv1alpha1.VolumeContent{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind VolumeContent")
			err := k8sClient.Get(ctx, typeNamespacedName, volumecontent)
			if err != nil && errors.IsNotFound(err) {
				resource := &contentv1alpha1.VolumeContent{
					ObjectMeta: metav1.ObjectMeta{
						Name:      resourceName,
						Namespace: resourceNamespace,
					},
					Spec: testResource().Spec,
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			resource := &contentv1alpha1.VolumeContent{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance VolumeContent")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
			Expect(k8sClient.Get(ctx, typeNamespacedName, resource)).To(Succeed())
			resource.Finalizers = nil
			Expect(k8sClient.Update(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &VolumeContentReconciler{
				Client:      k8sClient,
				Scheme:      k8sClient.Scheme(),
				WorkerImage: "worker:v1",
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, volumecontent)).To(Succeed())
			Expect(meta.IsStatusConditionTrue(volumecontent.Status.Conditions, "Stalled")).To(BeTrue())
			Expect(volumecontent.Status.Conditions).To(ContainElement(HaveField("Reason", "PVCNotFound")))
		})
	})

	It("validates immutable targets and pinned revisions through the API server", func() {
		resource := testResource()
		resource.Name = "schema-validation"
		resource.UID = ""
		resource.Spec.Source.Git.Revision = "main"
		Expect(k8sClient.Create(ctx, resource)).NotTo(Succeed())
		resource.Spec.Source.Git.Revision = strings.Repeat("a", 40)
		Expect(k8sClient.Create(ctx, resource)).To(Succeed())
		resource.Spec.Target.Path = "/other"
		Expect(k8sClient.Update(ctx, resource)).NotTo(Succeed())
		Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
	})

	It("records a completed Job using the real status subresource", func() {
		resource := testResource()
		resource.Name = "real-status"
		resource.UID = ""
		resource.Spec.Target.ClaimName = "real-status"
		resource.Spec.Strategy = contentv1alpha1.RevisionStrategy{}
		Expect(k8sClient.Create(ctx, resource)).To(Succeed())
		Expect(resource.Spec.Strategy.RetainRevisions).To(Equal(int32(2)))
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "real-status", Namespace: "default"}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource2Gi()}}}}
		Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
		r := &VolumeContentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), WorkerImage: "worker:v1"}
		request := reconcile.Request{NamespacedName: types.NamespacedName{Name: resource.Name, Namespace: resource.Namespace}}
		for range 2 {
			_, err := r.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(k8sClient.Get(ctx, request.NamespacedName, resource)).To(Succeed())
		Expect(resource.Status.ActiveJob).NotTo(BeNil())
		job := &batchv1.Job{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: resource.Status.ActiveJob.Name, Namespace: "default"}, job)).To(Succeed())
		now := metav1.Now()
		job.Status.StartTime = &now
		job.Status.CompletionTime = &now
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, LastTransitionTime: now},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: now},
		}
		Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())
		_, err := r.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, request.NamespacedName, resource)).To(Succeed())
		Expect(meta.IsStatusConditionTrue(resource.Status.Conditions, "Ready")).To(BeTrue())
		Expect(resource.Status.LastAppliedPVCUID).To(Equal(string(pvc.UID)))
		Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		for range 2 {
			_, err = r.Reconcile(ctx, request)
			Expect(err).NotTo(HaveOccurred())
		}
	})
})

func resource2Gi() resource.Quantity { return resource.MustParse("2Gi") }
