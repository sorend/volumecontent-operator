package executor

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
)

func ReferencesPVC(pod *corev1.Pod, claim string) bool {
	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == claim {
			return true
		}
	}
	return false
}

func PodStopped(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// Node resolves basic RWO colocation; terminating pods still count as consumers.
// Unscheduled consumers are not a topology hint. WFFC may be provisioned by the
// worker first, so users must arrange intended workload topology before syncing.
func Node(pvc *corev1.PersistentVolumeClaim, pods []corev1.Pod) (string, error) {
	rwo, rwop := false, false
	for _, mode := range pvc.Spec.AccessModes {
		rwo = rwo || mode == corev1.ReadWriteOnce
		rwop = rwop || mode == corev1.ReadWriteOncePod
	}
	node := ""
	for i := range pods {
		pod := &pods[i]
		if PodStopped(pod) || !ReferencesPVC(pod, pvc.Name) {
			continue
		}
		if rwop {
			return "", fmt.Errorf("ReadWriteOncePod PVC has an active consumer")
		}
		if !rwo || pod.Spec.NodeName == "" {
			continue
		}
		if node != "" && node != pod.Spec.NodeName {
			return "", fmt.Errorf("ReadWriteOnce PVC has consumers on multiple nodes")
		}
		node = pod.Spec.NodeName
	}
	return node, nil
}
