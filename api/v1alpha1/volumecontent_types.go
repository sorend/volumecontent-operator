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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// VolumeContentSpec defines the desired filesystem content.
type VolumeContentSpec struct {
	Source ContentSource `json:"source"`
	// target is immutable. Recreate the resource to manage a different destination.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="target is immutable"
	Target ContentTarget `json:"target"`
	// +kubebuilder:default={type:Revisioned,retainRevisions:2}
	Strategy RevisionStrategy `json:"strategy,omitempty"`
	// +kubebuilder:validation:Enum=OnChange
	// +kubebuilder:default=OnChange
	Mode string `json:"mode,omitempty"`
	// suspend prevents new Jobs; an already running Job is allowed to finish.
	Suspend bool `json:"suspend,omitempty"`
}

type ContentSource struct {
	Git GitSource `json:"git"`
}

type GitSource struct {
	// repository is an HTTPS or SSH URL, without embedded credentials.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	Repository string `json:"repository"`
	// revision is a full immutable SHA-1 commit ID, not a branch or tag.
	// +kubebuilder:validation:Pattern="^[0-9a-f]{40}$"
	Revision string `json:"revision"`
	// path selects a repository directory. Empty or dot means the repository root.
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path,omitempty"`
	// secretRef is mounted into the worker, never read by the controller.
	SecretRef *SecretReference `json:"secretRef,omitempty"`
}

type SecretReference struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

type ContentTarget struct {
	// claimName references an existing PVC in the resource namespace.
	// +kubebuilder:validation:MinLength=1
	ClaimName string `json:"claimName"`
	// path is a non-root directory relative to the PVC root; a leading slash is allowed.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`
}

type RevisionStrategy struct {
	// +kubebuilder:validation:Enum=Revisioned
	// +kubebuilder:default=Revisioned
	Type string `json:"type,omitempty"`
	// retainRevisions includes the active release.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=2
	RetainRevisions int32 `json:"retainRevisions,omitempty"`
}

// VolumeContentStatus defines the observed state of VolumeContent.
type VolumeContentStatus struct {
	ObservedGeneration    int64         `json:"observedGeneration,omitempty"`
	LastAppliedRevision   string        `json:"lastAppliedRevision,omitempty"`
	LastAttemptedRevision string        `json:"lastAttemptedRevision,omitempty"`
	LastAppliedIdentity   string        `json:"lastAppliedIdentity,omitempty"`
	LastAppliedPVCUID     string        `json:"lastAppliedPVCUID,omitempty"`
	LastSyncTime          *metav1.Time  `json:"lastSyncTime,omitempty"`
	ActiveJob             *JobReference `json:"activeJob,omitempty"`
	// attemptedIdentity and attempts persist the bounded retry budget across restarts.
	AttemptedIdentity string       `json:"attemptedIdentity,omitempty"`
	Attempts          int32        `json:"attempts,omitempty"`
	NextRetryTime     *metav1.Time `json:"nextRetryTime,omitempty"`
	// conditions include Ready (desired identity applied), Available (a previous
	// publication exists on this PVC), Reconciling (pending/running), and Stalled.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

type JobReference struct {
	Name string `json:"name"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vc,scope=Namespaced
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=".status.conditions[?(@.type=='Available')].status"
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=".status.lastAppliedRevision"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// VolumeContent is the Schema for the volumecontents API
type VolumeContent struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of VolumeContent
	// +required
	Spec VolumeContentSpec `json:"spec"`

	// status defines the observed state of VolumeContent
	// +optional
	Status VolumeContentStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// VolumeContentList contains a list of VolumeContent
type VolumeContentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []VolumeContent `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &VolumeContent{}, &VolumeContentList{})
		return nil
	})
}
