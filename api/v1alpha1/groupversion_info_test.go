package v1alpha1

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

func TestVolumeContentAPIVersion(t *testing.T) {
	const expected = "content.sorend.github.com/v1alpha1"
	if actual := SchemeGroupVersion.String(); actual != expected {
		t.Fatalf("API version = %q, want %q", actual, expected)
	}
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kinds, _, err := scheme.ObjectKinds(&VolumeContent{})
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 1 || kinds[0] != SchemeGroupVersion.WithKind("VolumeContent") {
		t.Fatalf("VolumeContent registered with unexpected kinds: %v", kinds)
	}
}
