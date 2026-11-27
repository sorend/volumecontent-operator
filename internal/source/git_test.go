package source

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepository(t *testing.T) {
	for _, repository := range []string{"https://github.com/example/site.git", "ssh://git@example.com/site.git", "git@example.com:org/site.git"} {
		if err := ValidateRepository(repository); err != nil {
			t.Fatalf("%s: %v", repository, err)
		}
	}
	for _, repository := range []string{"/local/repo", "file:///local/repo", "http://example.com/site.git", "ext::command", "https://token@example.com/repo", "ssh://git:password@example.com/repo", "https://example.com/repo?secret=x", "https://example.com/repo\n", "ssh://-option@example.com/repo", "ssh://git@-option/repo", "-user@example.com:repo.git"} {
		if err := ValidateRepository(repository); err == nil {
			t.Fatalf("unsafe repository accepted: %s", repository)
		}
	}
}

func TestAskPassReadsMountedSecret(t *testing.T) {
	directory := t.TempDir()
	for name, value := range map[string]string{"username": "git-user\n", "password": "secret-token\n"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for prompt, expected := range map[string]string{"Username for 'https://example.com':": "git-user", "Password for 'https://example.com':": "secret-token"} {
		actual, err := AskPass(directory, prompt)
		if err != nil || actual != expected {
			t.Fatalf("askpass=%q error=%v", actual, err)
		}
	}
	if _, err := AskPass(t.TempDir(), "Password:"); err == nil {
		t.Fatal("missing credentials accepted")
	}
}

func TestArchiveSafety(t *testing.T) {
	for name, header := range map[string]*tar.Header{
		"traversal": {Name: "../escape", Typeflag: tar.TypeReg},
		"absolute":  {Name: "/escape", Typeflag: tar.TypeReg},
		"symlink":   {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../../escape"},
		"hardlink":  {Name: "link", Typeflag: tar.TypeLink, Linkname: "../../escape"},
		"device":    {Name: "device", Typeflag: tar.TypeChar},
	} {
		t.Run(name, func(t *testing.T) {
			var data bytes.Buffer
			writer := tar.NewWriter(&data)
			if err := writer.WriteHeader(header); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err := extract(context.Background(), &data, root, 1024, 10); err == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}

func TestExtractionLimitsAndLFS(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		bytes       int64
		files       int
	}{{"size", "12345", 4, 10}, {"files", "a", 10, 0}, {"lfs", "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1\n", 1024, 10}} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			writer := tar.NewWriter(&data)
			if err := writer.WriteHeader(&tar.Header{Name: "file", Typeflag: tar.TypeReg, Size: int64(len(tc.value))}); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write([]byte(tc.value)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err := extract(context.Background(), &data, root, tc.bytes, tc.files); err == nil {
				t.Fatal("limit not enforced")
			}
		})
	}
}

func TestGitExactRevisionAndDirectory(t *testing.T) {
	repository := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repository
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init")
	if err := os.Mkdir(filepath.Join(repository, "public"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(repository, "public/index.html")
	if err := os.WriteFile(file, []byte("first"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "first")
	revision := git("rev-parse", "HEAD")
	if err := os.WriteFile(file, []byte("second"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "second")
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	g := Git{Repository: "file://" + repository, Revision: revision, Path: "public"}
	// The unexported implementation accepts a local fixture; the production
	// Fetch entry point always rejects file repositories.
	if err := g.fetch(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile("index.html")
	if err != nil || string(data) != "first" {
		t.Fatalf("fetched=%q, error=%v", data, err)
	}
	if err := g.Fetch(context.Background(), root); err == nil {
		t.Fatal("production Fetch allowed local source")
	}
	rootDirectory, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rootDirectory.Close() }()
	g.Path = ""
	if err := g.fetch(context.Background(), rootDirectory); err != nil {
		t.Fatal(err)
	}
	data, err = rootDirectory.ReadFile("public/index.html")
	if err != nil || string(data) != "first" {
		t.Fatalf("repository root=%q, error=%v", data, err)
	}
	for _, selected := range []string{"missing", "public/index.html"} {
		g.Path = selected
		if err := g.fetch(context.Background(), root); err == nil {
			t.Fatalf("invalid directory accepted: %s", selected)
		}
	}
	g.Path = "public"
	g.Revision = strings.Repeat("0", 40)
	if err := g.fetch(context.Background(), root); err == nil {
		t.Fatal("missing revision accepted")
	}
}
