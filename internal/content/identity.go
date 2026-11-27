package content

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	contentv1alpha1 "github.com/sorend/volumecontent-operator/api/v1alpha1"
)

var CommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var IdentityPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CleanPath rejects traversal rather than silently normalizing it away.
func CleanPath(value string, target bool) (string, error) {
	if strings.ContainsAny(value, "\\\x00\r\n") {
		return "", fmt.Errorf("invalid path characters")
	}
	if target {
		value = strings.TrimPrefix(value, "/")
	} else if strings.HasPrefix(value, "/") {
		return "", fmt.Errorf("source path must be relative")
	}
	for part := range strings.SplitSeq(value, "/") {
		if part == ".." || part == ".git" {
			return "", fmt.Errorf("path contains a forbidden component")
		}
	}
	value = path.Clean(value)
	if strings.HasPrefix(value, "/") || (target && value == ".") {
		return "", fmt.Errorf("target must be a non-root directory")
	}
	return value, nil
}

func Retention(s contentv1alpha1.RevisionStrategy) int32 {
	if s.RetainRevisions == 0 {
		return 2
	}
	return s.RetainRevisions
}

// Identity deliberately excludes suspend and includes the PVC incarnation, worker
// implementation and manual request token. It is not a digest of filesystem bytes.
func Identity(vc *contentv1alpha1.VolumeContent, pvcUID, image string) string {
	sourcePath, _ := CleanPath(vc.Spec.Source.Git.Path, false)
	targetPath, _ := CleanPath(vc.Spec.Target.Path, true)
	payload := struct {
		Git                                                  contentv1alpha1.GitSource
		SourcePath, TargetPath, PVCUID, WorkerImage, Request string
		Retention                                            int32
	}{vc.Spec.Source.Git, sourcePath, targetPath, pvcUID, image,
		vc.Annotations[contentv1alpha1.GroupVersion.Group+"/reconcile-request"], Retention(vc.Spec.Strategy)}
	payload.Git.Path = sourcePath
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
