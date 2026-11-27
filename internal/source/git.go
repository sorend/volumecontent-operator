package source

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sorend/volumecontent-operator/internal/content"
)

type Git struct {
	Repository, Revision, Path, CredentialsDir string
	// MaxBytes and MaxFiles bound extracted content, not Git's network transfer.
	MaxBytes int64
	MaxFiles int
}

var scpURL = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*@[a-zA-Z0-9][a-zA-Z0-9.-]*:[a-zA-Z0-9._/-]+$`)
var sshUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*$`)

func ValidateRepository(repository string) error {
	if scpURL.MatchString(repository) {
		return nil
	}
	u, err := url.Parse(repository)
	if err != nil || u.Hostname() == "" || u.Path == "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(repository, "\x00\r\n\\") {
		return fmt.Errorf("repository must be an HTTPS or SSH URL without query or fragment")
	}
	if u.Scheme != "https" && u.Scheme != "ssh" {
		return fmt.Errorf("only HTTPS and SSH repositories are supported")
	}
	if strings.HasPrefix(u.Hostname(), "-") {
		return fmt.Errorf("invalid repository hostname")
	}
	if u.User != nil {
		if u.Scheme == "https" {
			return fmt.Errorf("HTTPS credentials must use secretRef")
		}
		if _, password := u.User.Password(); password {
			return fmt.Errorf("SSH passwords in URLs are forbidden")
		}
		if !sshUser.MatchString(u.User.Username()) {
			return fmt.Errorf("invalid SSH username")
		}
	}
	return nil
}

func (g Git) Fetch(ctx context.Context, destination *os.Root) error {
	if err := ValidateRepository(g.Repository); err != nil {
		return err
	}
	return g.fetch(ctx, destination)
}

func (g Git) fetch(ctx context.Context, destination *os.Root) error {
	if !content.CommitPattern.MatchString(g.Revision) {
		return fmt.Errorf("revision must be a full lowercase commit SHA")
	}
	sourcePath, err := content.CleanPath(g.Path, false)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "volumecontent-git-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "TMPDIR=" + work, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https:ssh:file"}
	if g.CredentialsDir != "" {
		if strings.HasPrefix(g.Repository, "https://") {
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			env = append(env, "GIT_ASKPASS="+executable, "VOLUMECONTENT_ASKPASS_DIR="+g.CredentialsDir)
		} else {
			key, err := os.ReadFile(filepath.Join(g.CredentialsDir, "ssh-privatekey"))
			if err != nil {
				return fmt.Errorf("SSH secret requires ssh-privatekey")
			}
			if _, err := os.Stat(filepath.Join(g.CredentialsDir, "known_hosts")); err != nil {
				return fmt.Errorf("SSH secret requires known_hosts")
			}
			keyFile := filepath.Join(work, "key")
			if err := os.WriteFile(keyFile, key, 0600); err != nil {
				return err
			}
			// Paths are generated internally; credential mount paths are fixed in Jobs.
			env = append(env, "GIT_SSH_COMMAND=ssh -F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o UserKnownHostsFile="+shellQuote(filepath.Join(g.CredentialsDir, "known_hosts"))+" -i "+shellQuote(keyFile))
		}
	} else {
		env = append(env, "GIT_SSH_COMMAND=ssh -F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=yes")
	}
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = work
		cmd.Env = env
		return cmd
	}
	if err := command("init", "--bare", "--template=", ".").Run(); err != nil {
		return fmt.Errorf("could not initialize Git workspace")
	}
	if err := command("-c", "http.followRedirects=false", "fetch", "--no-tags", "--depth=1", "--", g.Repository, g.Revision).Run(); err != nil {
		return fmt.Errorf("Git fetch failed; verify repository, revision and credentials")
	}
	actual, err := command("rev-parse", "--verify", "FETCH_HEAD^{commit}").Output()
	if err != nil || strings.TrimSpace(string(actual)) != g.Revision {
		return fmt.Errorf("fetched commit does not match requested revision")
	}
	tree := g.Revision + "^{tree}"
	if sourcePath != "." {
		tree = g.Revision + ":" + sourcePath
	}
	kind, err := command("cat-file", "-t", tree).Output()
	if err != nil || strings.TrimSpace(string(kind)) != "tree" {
		return fmt.Errorf("source path is not a Git directory")
	}
	// Git archive would silently omit submodule contents. Refuse that ambiguity.
	listing, err := command("ls-tree", "-r", tree).Output()
	if err != nil {
		return fmt.Errorf("could not inspect Git tree")
	}
	for line := range strings.SplitSeq(string(listing), "\n") {
		if strings.HasPrefix(line, "160000 ") {
			return fmt.Errorf("Git submodules are not supported")
		}
	}
	archive := command("archive", "--format=tar", tree)
	stdout, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	if err := archive.Start(); err != nil {
		return fmt.Errorf("could not start Git archive")
	}
	if g.MaxBytes == 0 {
		g.MaxBytes = 1 << 30
	}
	if g.MaxFiles == 0 {
		g.MaxFiles = 100000
	}
	err = extract(ctx, stdout, destination, g.MaxBytes, g.MaxFiles)
	if err != nil {
		_ = archive.Process.Kill()
	}
	waitErr := archive.Wait()
	if err != nil {
		return err
	}
	if waitErr != nil {
		return fmt.Errorf("Git archive failed")
	}
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// AskPass is invoked by Git in a subprocess. It never logs credentials.
func AskPass(directory, prompt string) (string, error) {
	key := "password"
	if strings.Contains(strings.ToLower(prompt), "username") {
		key = "username"
	}
	data, err := os.ReadFile(filepath.Join(directory, key))
	if err != nil {
		return "", fmt.Errorf("HTTPS secret requires username and password")
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

func extract(ctx context.Context, reader io.Reader, root *os.Root, maxBytes int64, maxFiles int) error {
	archive := tar.NewReader(reader)
	var bytes int64
	files := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		files++
		if files > maxFiles {
			return fmt.Errorf("content exceeds file count limit")
		}
		name, err := content.CleanPath(header.Name, false)
		if err != nil || name == "." {
			return fmt.Errorf("archive contains unsafe path")
		}
		if header.Size < 0 || header.Size > maxBytes-bytes {
			return fmt.Errorf("content exceeds size limit")
		}
		bytes += header.Size
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			prefix := make([]byte, min(header.Size, 1024))
			if _, err := io.ReadFull(archive, prefix); err != nil {
				return err
			}
			if strings.HasPrefix(string(prefix), "version https://git-lfs.github.com/spec/v1\n") {
				return fmt.Errorf("Git LFS pointers are not supported")
			}
			if err := root.MkdirAll(path.Dir(name), 0755); err != nil {
				return err
			}
			mode := os.FileMode(0644)
			if header.Mode&0111 != 0 {
				mode = 0755
			}
			file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, copyErr := file.Write(prefix)
			if copyErr == nil {
				_, copyErr = io.CopyN(file, archive, header.Size-int64(len(prefix)))
			}
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return fmt.Errorf("symlinks, hard links and special files are not supported")
		}
	}
}
