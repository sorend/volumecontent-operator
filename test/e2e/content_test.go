//go:build e2e

package e2e

import (
	"fmt"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/gomega"
	"github.com/sorend/volumecontent-operator/test/utils"
)

func runContentScenario() {
	manifest := fmt.Sprintf(`apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: content-test
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: content-reader
spec:
  automountServiceAccountToken: false
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: reader
      image: %s
      command: [/bin/sh, -c, 'sleep 3600']
      securityContext:
        readOnlyRootFilesystem: true
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]
      volumeMounts:
        - name: content
          mountPath: /content
          readOnly: true
  volumes:
    - name: content
      persistentVolumeClaim:
        claimName: content-test
---
apiVersion: content.storage.example.io/v1alpha1
kind: VolumeContent
metadata:
  name: content-test
spec:
  source:
    git:
      repository: https://github.com/octocat/Hello-World.git
      revision: 7fd1a60b01f91b314f59955a4e4d4e80d8edf11d
  target:
    claimName: content-test
    path: /site
`, workerImage)
	cmd := exec.Command("kubectl", "apply", "-n", namespace, "-f", "-")
	cmd.Stdin = strings.NewReader(manifest)
	_, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred())
	condition := func(kind string) string {
		output, err := utils.Run(exec.Command("kubectl", "get", "volumecontent", "content-test", "-n", namespace, "-o", "jsonpath={.status.conditions[?(@.type=='"+kind+"')].status}"))
		if err != nil { return err.Error() }; return output
	}
	Eventually(func() string { return condition("Ready") }, 5*time.Minute).Should(Equal("True"))
	read := func() string {
		output, err := utils.Run(exec.Command("kubectl", "exec", "-n", namespace, "content-reader", "--", "cat", "/content/site/current/README"))
		if err != nil { return err.Error() }; return output
	}
	Eventually(read).Should(ContainSubstring("Hello World!"))
	_, err = utils.Run(exec.Command("kubectl", "patch", "volumecontent", "content-test", "-n", namespace, "--type=merge", "-p", `{"spec":{"source":{"git":{"revision":"0000000000000000000000000000000000000000"}}}}`))
	Expect(err).NotTo(HaveOccurred())
	Eventually(func() string { return condition("Ready") }).Should(Equal("False"))
	Eventually(func() string { return condition("Available") }).Should(Equal("True"))
	// Wait for an actual failed worker, not just the initial progressing status.
	Eventually(func() string { return condition("Stalled") }, 5*time.Minute).Should(Equal("True"))
	Expect(read()).To(ContainSubstring("Hello World!"))
	_, err = utils.Run(exec.Command("kubectl", "delete", "volumecontent", "content-test", "-n", namespace, "--timeout=60s"))
	Expect(err).NotTo(HaveOccurred())
	Expect(read()).To(ContainSubstring("Hello World!"))
}
