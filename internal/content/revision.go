package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Metadata struct {
	Identity    string    `json:"identity"`
	Repository  string    `json:"repository"`
	Revision    string    `json:"revision"`
	SourcePath  string    `json:"path"`
	PublishedAt time.Time `json:"publishedAt"`
}

// Fetcher writes only into the new, empty staging directory.
type Fetcher func(context.Context, *os.Root) error

// Publish confines all filesystem access to the PVC using os.Root. Only directories
// created by this publisher and carrying its metadata are eligible for pruning.
// Source symlinks are not supported in the MVP. Local activation is atomic, but is
// not a distributed transaction or a guarantee against storage power loss.
func Publish(ctx context.Context, volume, target, owner string, metadata Metadata, retain int, fetch Fetcher) error {
	if !IdentityPattern.MatchString(metadata.Identity) || !CommitPattern.MatchString(metadata.Revision) {
		return fmt.Errorf("invalid content identity or revision")
	}
	if retain < 1 || retain > 100 || owner == "" {
		return fmt.Errorf("invalid retention or owner")
	}
	target, err := CleanPath(target, true)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(volume)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := mkdirSafe(root, target); err != nil {
		return err
	}
	managed, err := root.OpenRoot(target)
	if err != nil {
		return err
	}
	defer func() { _ = managed.Close() }()
	for _, directory := range []string{".volumecontent", "releases"} {
		if err := mkdirSafe(managed, directory); err != nil {
			return err
		}
	}
	lock, err := managed.OpenFile(".volumecontent/lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("another worker holds the target lock: %w", err)
	}
	defer func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN) }()
	if err := ensureOwner(managed, owner); err != nil {
		return err
	}
	if info, err := managed.Lstat("current"); err == nil && info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("current exists and is not a symlink")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := stageRelease(ctx, managed, metadata, fetch); err != nil {
		return err
	}
	release := "releases/" + metadata.Identity
	link := ".volumecontent/current-" + metadata.Identity
	if err := managed.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// The link is moved from the internal directory to the target root before
	// resolution; its relative destination must be relative to the final location.
	if err := managed.Symlink(release, link); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := managed.Rename(link, "current"); err != nil {
		return err
	}
	// Publication is committed. A pruning error must not pretend it did not
	// publish; report it in worker logs, while allowing the Job to succeed.
	if err := prune(managed, metadata.Identity, retain); err != nil {
		fmt.Fprintln(os.Stderr, "Release published; retention cleanup failed:", err)
	}
	return nil
}

func stageRelease(ctx context.Context, managed *os.Root, metadata Metadata, fetch Fetcher) error {
	// The target lock is held. Remove only our interrupted staging directories,
	// never active or unknown releases, before rebuilding an unpublished stage.
	entries, err := fs.ReadDir(managed.FS(), ".volumecontent")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if suffix, ok := strings.CutPrefix(entry.Name(), "staging-"); ok && IdentityPattern.MatchString(suffix) {
			if err := managed.RemoveAll(".volumecontent/" + entry.Name()); err != nil {
				return err
			}
		}
	}
	stage := ".volumecontent/staging-" + metadata.Identity
	if err := managed.Mkdir(stage, 0755); err != nil {
		return err
	}
	defer func() { _ = managed.RemoveAll(stage) }()
	staging, err := managed.OpenRoot(stage)
	if err != nil {
		return err
	}
	err = fetch(ctx, staging)
	closeErr := staging.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	release := "releases/" + metadata.Identity
	metaPath := ".volumecontent/" + metadata.Identity + ".json"
	metadata.PublishedAt = time.Now().UTC()
	if info, err := managed.Lstat(release); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("release is not a directory")
		}
		old, err := readMetadata(managed, metaPath)
		if err != nil || old.Identity != metadata.Identity || old.Revision != metadata.Revision || old.Repository != metadata.Repository || old.SourcePath != metadata.SourcePath {
			return fmt.Errorf("existing release has no matching metadata")
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		// Persist validated metadata first so interrupted renames can be recovered.
		if err := writeJSON(managed, metaPath, metadata); err != nil {
			return err
		}
		if err := managed.Rename(stage, release); err != nil {
			return err
		}
	} else {
		return err
	}
	return writeJSON(managed, metaPath, metadata)
}

func mkdirSafe(root *os.Root, directory string) error {
	parts := strings.Split(directory, "/")
	for i := range parts {
		name := path.Join(parts[:i+1]...)
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(name, 0755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("managed path component is not a directory")
		}
	}
	return nil
}

func ensureOwner(root *os.Root, owner string) error {
	const file = ".volumecontent/owner.json"
	data, err := root.ReadFile(file)
	if err == nil {
		var recorded string
		if json.Unmarshal(data, &recorded) != nil || recorded != owner {
			return fmt.Errorf("target belongs to another resource")
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Refuse adoption of arbitrary existing content/layouts.
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != ".volumecontent" && entry.Name() != "releases" {
			return fmt.Errorf("target is not empty and has no ownership metadata")
		}
	}
	entries, err = fs.ReadDir(root.FS(), "releases")
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("unowned releases directory is not empty")
	}
	return writeJSON(root, file, owner)
}

func writeJSON(root *os.Root, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temporary := name + ".tmp"
	// Unlink an interrupted temp file, then exclusively create a fresh inode.
	// Never truncate an existing inode that might be a hard link to other data.
	if err := root.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY|unix.O_NOFOLLOW, 0644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(temporary, name)
}

func readMetadata(root *os.Root, name string) (Metadata, error) {
	var metadata Metadata
	data, err := root.ReadFile(name)
	if err != nil {
		return metadata, err
	}
	err = json.Unmarshal(data, &metadata)
	return metadata, err
}

func prune(root *os.Root, current string, retain int) error {
	entries, err := fs.ReadDir(root.FS(), "releases")
	if err != nil {
		return err
	}
	var candidates []Metadata
	for _, entry := range entries {
		if !entry.IsDir() || !IdentityPattern.MatchString(entry.Name()) {
			continue
		}
		metadata, err := readMetadata(root, ".volumecontent/"+entry.Name()+".json")
		if err != nil || metadata.Identity != entry.Name() {
			continue
		}
		if metadata.Identity != current {
			candidates = append(candidates, metadata)
		}
	}
	slices.SortFunc(candidates, func(a, b Metadata) int { return b.PublishedAt.Compare(a.PublishedAt) })
	for i := retain - 1; i < len(candidates); i++ {
		identity := candidates[i].Identity
		if err := root.RemoveAll("releases/" + identity); err != nil {
			return err
		}
		if err := root.Remove(".volumecontent/" + identity + ".json"); err != nil {
			return err
		}
	}
	return nil
}
