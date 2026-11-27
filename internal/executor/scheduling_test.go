package executor

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func consumer(node string) corev1.Pod {
	return corev1.Pod{Spec: corev1.PodSpec{NodeName: node, Volumes: []corev1.Volume{{VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "site"}}}}}}
}

func TestScheduling(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode corev1.PersistentVolumeAccessMode
		pods []corev1.Pod
		want string
		fail bool
	}{
		{"RWO colocation", corev1.ReadWriteOnce, []corev1.Pod{consumer("node1")}, "node1", false},
		{"RWO conflict", corev1.ReadWriteOnce, []corev1.Pod{consumer("node1"), consumer("node2")}, "", true},
		{"RWX", corev1.ReadWriteMany, []corev1.Pod{consumer("node1"), consumer("node2")}, "", false},
		{"RWOP consumed", corev1.ReadWriteOncePod, []corev1.Pod{consumer("")}, "", true},
		{"RWOP unused", corev1.ReadWriteOncePod, nil, "", false},
		{"RWO unused", corev1.ReadWriteOnce, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "site"}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{tc.mode}}}
			node, err := Node(pvc, tc.pods)
			if (err != nil) != tc.fail || node != tc.want {
				t.Fatalf("node=%q error=%v", node, err)
			}
		})
	}
}
