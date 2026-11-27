package content

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func metadata(id string) Metadata {
	return Metadata{Identity: strings.Repeat(id, 64), Repository: "https://example.com/site.git", Revision: strings.Repeat(id, 40), SourcePath: "public"}
}

func writer(value string) Fetcher {
	return func(_ context.Context, root *os.Root) error { return root.WriteFile("index.html", []byte(value), 0644) }
}

func TestPublicationAndRetention(t *testing.T) {
	volume := t.TempDir()
	publish := func(id string) {
		t.Helper()
		if err := Publish(context.Background(), volume, "/site", "default/site", metadata(id), 2, writer(id)); err != nil {
			t.Fatal(err)
		}
	}
	publish("a")
	publish("b")
	publish("c")
	data, err := os.ReadFile(filepath.Join(volume, "site/current/index.html"))
	if err != nil || string(data) != "c" {
		t.Fatalf("current=%q, error=%v", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(volume, "site/releases"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("releases=%v, error=%v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(volume, "site/releases", metadata("a").Identity)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oldest release was not pruned")
	}
	// Rollback is another publication, and must keep the rollback release active.
	publish("b")
	data, err = os.ReadFile(filepath.Join(volume, "site/current/index.html"))
	if err != nil || string(data) != "b" {
		t.Fatalf("rollback=%q, error=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(volume, "site/current/.volumecontent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("internal metadata is application-visible")
	}
}

func TestFailureAndCancellationPreserveCurrent(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "fetch failure", true: "cancellation"}[cancelled], func(t *testing.T) {
			volume := t.TempDir()
			if err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 2, writer("old")); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fetch := func(_ context.Context, root *os.Root) error {
				if err := root.WriteFile("index.html", []byte("partial"), 0644); err != nil {
					return err
				}
				if cancelled {
					cancel()
					return nil
				}
				return errors.New("network failed")
			}
			if err := Publish(ctx, volume, "site", "default/site", metadata("b"), 2, fetch); err == nil {
				t.Fatal("failure was reported as success")
			}
			data, err := os.ReadFile(filepath.Join(volume, "site/current/index.html"))
			if err != nil || string(data) != "old" {
				t.Fatalf("current=%q, error=%v", data, err)
			}
		})
	}
}

func TestUnsafeTargetAndOwnership(t *testing.T) {
	for _, target := range []string{"/", "../outside", "/site/../../outside", "//outside", "site\\outside", "site/.git"} {
		t.Run(target, func(t *testing.T) {
			if err := Publish(context.Background(), t.TempDir(), target, "default/site", metadata("a"), 2, writer("a")); err == nil {
				t.Fatal("unsafe target accepted")
			}
		})
	}
	volume, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(volume, "site")); err != nil {
		t.Fatal(err)
	}
	if err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 2, writer("a")); err == nil {
		t.Fatal("symlink target accepted")
	}
	volume = t.TempDir()
	if err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 2, writer("a")); err != nil {
		t.Fatal(err)
	}
	if err := Publish(context.Background(), volume, "site", "default/other", metadata("b"), 2, writer("b")); err == nil {
		t.Fatal("foreign owner accepted")
	}
}

func TestConcurrentWorkers(t *testing.T) {
	volume := t.TempDir()
	err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 2, func(ctx context.Context, root *os.Root) error {
		if err := Publish(ctx, volume, "site", "default/site", metadata("b"), 2, writer("b")); err == nil {
			t.Error("concurrent publisher acquired lock")
		}
		return writer("a")(ctx, root)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryAfterReleaseRename(t *testing.T) {
	volume := t.TempDir()
	if err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 2, writer("a")); err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after release materialization but before activation.
	root, err := os.OpenRoot(filepath.Join(volume, "site"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir("releases/"+metadata("b").Identity, 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("releases/"+metadata("b").Identity+"/index.html", []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(root, ".volumecontent/"+metadata("b").Identity+".json", metadata("b")); err != nil {
		t.Fatal(err)
	}
	if err := Publish(context.Background(), volume, "site", "default/site", metadata("b"), 2, writer("b")); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile("current/index.html")
	if err != nil || string(data) != "b" {
		t.Fatalf("recovered current=%q, error=%v", data, err)
	}
}

func TestUnownedContentIsNotDeleted(t *testing.T) {
	volume := t.TempDir()
	if err := os.Mkdir(filepath.Join(volume, "site"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(volume, "site/important.txt")
	if err := os.WriteFile(file, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Publish(context.Background(), volume, "site", "default/site", metadata("a"), 1, writer("a")); err == nil {
		t.Fatal("unowned directory adopted")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatal("unowned content modified")
	}
}

func TestMetadataDoesNotTruncateExistingHardLinks(t *testing.T) {
	directory := t.TempDir()
	important := filepath.Join(directory, "important")
	if err := os.WriteFile(important, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(important, filepath.Join(directory, "metadata.json.tmp")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := writeJSON(root, "metadata.json", metadata("a")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(important)
	if err != nil || string(data) != "keep" {
		t.Fatalf("unmanaged hard link was modified: %q, %v", data, err)
	}
}
