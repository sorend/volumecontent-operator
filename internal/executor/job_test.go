package executor

import (
	"strings"
	"testing"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestWorkerSecurityAndCredentials(t *testing.T) {
	vc := &contentv1alpha1.VolumeContent{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "default", UID: "owner"}, Spec: contentv1alpha1.VolumeContentSpec{Source: contentv1alpha1.ContentSource{Git: contentv1alpha1.GitSource{Repository: "https://example.com/site.git", Revision: strings.Repeat("a", 40), SecretRef: &contentv1alpha1.SecretReference{Name: "git-auth"}}}, Target: contentv1alpha1.ContentTarget{ClaimName: "site", Path: "/site"}}}
	job := Job(vc, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "site", UID: "pvc"}}, strings.Repeat("b", 64), "worker:v1", "node1", 1)
	pod := job.Spec.Template.Spec
	worker := pod.Containers[0]
	if *pod.AutomountServiceAccountToken || !*pod.SecurityContext.RunAsNonRoot || !*worker.SecurityContext.ReadOnlyRootFilesystem || *worker.SecurityContext.AllowPrivilegeEscalation {
		t.Fatal("unsafe worker security settings")
	}
	if pod.NodeName != "" || pod.Affinity == nil {
		t.Fatal("scheduler bypassed")
	}
	if *job.Spec.BackoffLimit != 0 {
		t.Fatal("Job retries must be controller-managed")
	}
	for _, arg := range worker.Args {
		if strings.Contains(arg, "git-auth") {
			t.Fatal("secret content or reference in arguments")
		}
	}
	found := false
	for _, volume := range pod.Volumes {
		if volume.Secret != nil && volume.Secret.SecretName == "git-auth" {
			found = true
		}
	}
	if !found {
		t.Fatal("credentials not mounted")
	}
	if JobName("owner", strings.Repeat("b", 64), 1) == JobName("owner", strings.Repeat("b", 64), 2) {
		t.Fatal("attempt omitted from Job identity")
	}
}
