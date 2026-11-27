package executor

import (
	"crypto/sha256"
	"fmt"
	"path"
	"strconv"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
	"github.com/sorend/volumecontent-operator/internal/content"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	OwnerLabel           = contentv1alpha1.GroupName + "/owner-uid"
	IdentityAnnotation   = contentv1alpha1.GroupName + "/identity"
	RevisionAnnotation   = contentv1alpha1.GroupName + "/revision"
	PVCUIDAnnotation     = contentv1alpha1.GroupName + "/pvc-uid"
	AttemptAnnotation    = contentv1alpha1.GroupName + "/attempt"
	ClaimOwnerAnnotation = contentv1alpha1.GroupName + "/owner-uid"
)

func JobName(uid, identity string, attempt int32) string {
	sum := sha256.Sum256([]byte(uid + ":" + identity + ":" + strconv.Itoa(int(attempt))))
	return fmt.Sprintf("vc-sync-%x", sum[:16])
}

func Job(vc *contentv1alpha1.VolumeContent, pvc *corev1.PersistentVolumeClaim, identity, image, node string, attempt int32) *batchv1.Job {
	target, _ := content.CleanPath(vc.Spec.Target.Path, true)
	labels := map[string]string{OwnerLabel: string(vc.UID), "app.kubernetes.io/managed-by": "volumecontent-operator"}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: JobName(string(vc.UID), identity, attempt), Namespace: vc.Namespace, Labels: labels,
			Annotations: map[string]string{IdentityAnnotation: identity, RevisionAnnotation: vc.Spec.Source.Git.Revision, PVCUIDAnnotation: string(pvc.UID), AttemptAnnotation: strconv.Itoa(int(attempt))}},
		Spec: batchv1.JobSpec{BackoffLimit: new(int32(0)), ActiveDeadlineSeconds: new(int64(1800)),
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
				RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: new(false), TerminationGracePeriodSeconds: new(int64(30)),
				SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: new(true), RunAsUser: new(int64(65532)), RunAsGroup: new(int64(65532)), FSGroup: new(int64(65532)), FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{{Name: "worker", Image: image, ImagePullPolicy: corev1.PullIfNotPresent,
					Args:            []string{"sync", "--repository=" + vc.Spec.Source.Git.Repository, "--revision=" + vc.Spec.Source.Git.Revision, "--source-path=" + vc.Spec.Source.Git.Path, "--target-path=" + target, "--identity=" + identity, "--owner=" + path.Join(vc.Namespace, vc.Name), "--retain-revisions=" + strconv.Itoa(int(content.Retention(vc.Spec.Strategy)))},
					Env:             []corev1.EnvVar{{Name: "TMPDIR", Value: "/tmp"}},
					SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: new(false), ReadOnlyRootFilesystem: new(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					Resources:       corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")}, Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("512Mi")}},
					VolumeMounts:    []corev1.VolumeMount{{Name: "content", MountPath: "/content"}, {Name: "tmp", MountPath: "/tmp"}}}},
				Volumes: []corev1.Volume{{Name: "content", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}}}, {Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: new(resource.MustParse("2Gi"))}}}},
			}}},
	}
	if node != "" {
		// A field selector affinity pins to the exact node without assuming that a
		// kubernetes.io/hostname label equals its name, or bypassing the scheduler.
		job.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}}}}}
	}
	if secret := vc.Spec.Source.Git.SecretRef; secret != nil {
		job.Spec.Template.Spec.Volumes = append(job.Spec.Template.Spec.Volumes, corev1.Volume{Name: "credentials", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret.Name, DefaultMode: new(int32(0440))}}})
		worker := &job.Spec.Template.Spec.Containers[0]
		worker.VolumeMounts = append(worker.VolumeMounts, corev1.VolumeMount{Name: "credentials", MountPath: "/credentials", ReadOnly: true})
		worker.Args = append(worker.Args, "--credentials-dir=/credentials")
	}
	return job
}
