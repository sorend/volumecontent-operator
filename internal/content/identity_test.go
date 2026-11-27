package content

import (
	"testing"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
)

func TestIdentityTracksRelevantChanges(t *testing.T) {
	vc := &contentv1alpha1.VolumeContent{Spec: contentv1alpha1.VolumeContentSpec{Source: contentv1alpha1.ContentSource{Git: contentv1alpha1.GitSource{Repository: "https://example.com/site.git", Revision: metadata("a").Revision}}, Target: contentv1alpha1.ContentTarget{ClaimName: "site", Path: "/site"}}}
	base := Identity(vc, "pvc1", "worker:v1")
	for name, mutate := range map[string]func(*contentv1alpha1.VolumeContent){
		"source path": func(v *contentv1alpha1.VolumeContent) { v.Spec.Source.Git.Path = "public" },
		"repository":  func(v *contentv1alpha1.VolumeContent) { v.Spec.Source.Git.Repository = "https://example.com/other.git" },
		"retention":   func(v *contentv1alpha1.VolumeContent) { v.Spec.Strategy.RetainRevisions = 3 },
		"request": func(v *contentv1alpha1.VolumeContent) {
			v.Annotations = map[string]string{contentv1alpha1.GroupVersion.Group + "/reconcile-request": "1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := vc.DeepCopy()
			mutate(changed)
			if Identity(changed, "pvc1", "worker:v1") == base {
				t.Fatal("identity unchanged")
			}
		})
	}
	if Identity(vc, "pvc2", "worker:v1") == base || Identity(vc, "pvc1", "worker:v2") == base {
		t.Fatal("PVC/worker replacement identity unchanged")
	}
	vc.Spec.Suspend = true
	if Identity(vc, "pvc1", "worker:v1") != base {
		t.Fatal("suspend should not change content identity")
	}
}
