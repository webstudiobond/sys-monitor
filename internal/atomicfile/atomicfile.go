// Package atomicfile replaces files atomically so an interrupted write never leaves truncated data behind.
package atomicfile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	partPrefix     = ".sys-monitor-"
	partSuffix     = ".part"
	partMode       = 0o600
	maxCreateTries = 16
)

var (
	openRoot     = os.OpenRoot
	osOpenFile   = os.OpenFile
	fileChmod    = (*os.File).Chmod
	fileClose    = (*os.File).Close
	fileStat     = (*os.File).Stat
	fileSync     = (*os.File).Sync
	rootClose    = (*os.Root).Close
	rootOpen     = (*os.Root).Open
	rootOpenFile = (*os.Root).OpenFile
	rootRemove   = (*os.Root).Remove
	rootRename   = (*os.Root).Rename
	rootStat     = (*os.Root).Stat
)

// OpenRoot opens the real directory at dir and returns a root confined to it. A symlink or any other
// non-directory in place of dir is refused, so that a caller never operates through a replaced path.
func OpenRoot(dir string) (*os.Root, error) {
	if dir == "" {
		return nil, errors.New("target directory must not be empty")
	}
	cleanDir := filepath.Clean(dir)
	opened, err := openVerifiedDir(cleanDir)
	if err != nil {
		return nil, err
	}
	return openConfinedRoot(cleanDir, opened)
}

// Write atomically replaces the file named name inside dir with data and sets its permissions to perm.
// perm must not carry bits beyond the permission bits, and the data is written to an owner-only
// temporary file first, so that partially written contents are never exposed by a broader perm.
func Write(dir, name string, data []byte, perm fs.FileMode) error {
	if err := validateName(name); err != nil {
		return err
	}
	if perm&^fs.ModePerm != 0 {
		return fmt.Errorf("invalid file mode %v: only permission bits are allowed", perm)
	}

	root, err := OpenRoot(dir)
	if err != nil {
		return err
	}

	writeErr := writeInRoot(root, name, data, perm)
	if closeErr := rootClose(root); closeErr != nil {
		return errors.Join(writeErr, fmt.Errorf("close directory %q: %w", filepath.Clean(dir), closeErr))
	}
	return writeErr
}

func validateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid target filename %q", name)
	}
	return nil
}

func openVerifiedDir(dir string) (fs.FileInfo, error) {
	file, err := osOpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return nil, fmt.Errorf("directory %q must be a real directory and not a symlink: %w", dir, err)
		}
		return nil, fmt.Errorf("open directory %q: %w", dir, err)
	}

	info, err := fileStat(file)
	if err != nil {
		err = fmt.Errorf("stat directory %q: %w", dir, err)
	}
	if closeErr := fileClose(file); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("close directory %q: %w", dir, closeErr))
	}
	if err != nil {
		return nil, err
	}
	return info, nil
}

func openConfinedRoot(dir string, opened fs.FileInfo) (*os.Root, error) {
	root, err := openRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open directory %q: %w", dir, err)
	}

	info, err := rootStat(root, ".")
	switch {
	case err != nil:
		err = fmt.Errorf("stat directory %q: %w", dir, err)
	case !os.SameFile(opened, info):
		err = fmt.Errorf("directory %q changed during open", dir)
	}
	if err != nil {
		if closeErr := rootClose(root); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close directory %q: %w", dir, closeErr))
		}
		return nil, err
	}
	return root, nil
}

func writeInRoot(root *os.Root, name string, data []byte, perm fs.FileMode) error {
	partName, part, err := createPart(root)
	if err != nil {
		return err
	}

	if err := writePart(part, name, data, perm); err != nil {
		return cleanupPart(root, partName, err)
	}

	if err := rootRename(root, partName, name); err != nil {
		return cleanupPart(root, partName, fmt.Errorf("rename %q to %q: %w", partName, name, err))
	}
	return syncDir(root)
}

func createPart(root *os.Root) (name string, part *os.File, err error) {
	for range maxCreateTries {
		candidate := partPrefix + rand.Text() + partSuffix
		file, openErr := rootOpenFile(root, candidate, os.O_CREATE|os.O_WRONLY|os.O_EXCL, partMode)
		if openErr == nil {
			return candidate, file, nil
		}
		if !errors.Is(openErr, os.ErrExist) {
			return "", nil, fmt.Errorf("create temporary file %q: %w", candidate, openErr)
		}
	}
	return "", nil, errors.New("create temporary file: unique name attempts exhausted")
}

func writePart(part *os.File, name string, data []byte, perm fs.FileMode) error {
	_, writeErr := part.Write(data)
	var flushErr error
	if writeErr == nil {
		flushErr = flushPart(part, perm)
	}

	closeErr := fileClose(part)
	if combined := errors.Join(writeErr, flushErr, closeErr); combined != nil {
		return fmt.Errorf("write %q: %w", name, combined)
	}
	return nil
}

func flushPart(part *os.File, perm fs.FileMode) error {
	if err := fileChmod(part, perm); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	if err := fileSync(part); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	return nil
}

func cleanupPart(root *os.Root, partName string, baseErr error) error {
	if rmErr := rootRemove(root, partName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return errors.Join(baseErr, fmt.Errorf("remove temporary file %q: %w", partName, rmErr))
	}
	return baseErr
}

func syncDir(root *os.Root) error {
	dir, err := rootOpen(root, ".")
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}

	syncErr := fileSync(dir)
	if syncErr != nil && isUnsupportedDirSyncErr(syncErr) {
		syncErr = nil
	}

	closeErr := fileClose(dir)
	if combined := errors.Join(syncErr, closeErr); combined != nil {
		return fmt.Errorf("sync directory: %w", combined)
	}
	return nil
}

func isUnsupportedDirSyncErr(err error) bool {
	return errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOSYS)
}
