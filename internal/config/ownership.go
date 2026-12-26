package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const maxConfigSize int64 = 64 * 1024

type trustPolicy struct {
	dirMode  func(fs.FileMode) bool
	fileMode func(fs.FileMode) bool
	dirDesc  string
	fileDesc string
}

func isDefaultDirMode(perm fs.FileMode) bool     { return perm == 0o700 }
func isDefaultFileMode(perm fs.FileMode) bool    { return perm == 0o400 }
func isCredentialDirMode(perm fs.FileMode) bool  { return perm == 0o500 || perm == 0o550 }
func isCredentialFileMode(perm fs.FileMode) bool { return perm == 0o400 || perm == 0o440 }

var (
	defaultTrustPolicy = trustPolicy{
		dirMode:  isDefaultDirMode,
		fileMode: isDefaultFileMode,
		dirDesc:  "0700",
		fileDesc: "0400",
	}
	credentialTrustPolicy = trustPolicy{
		dirMode:  isCredentialDirMode,
		fileMode: isCredentialFileMode,
		dirDesc:  "0500 or 0550",
		fileDesc: "0400 or 0440",
	}
)

type fileOwner struct {
	uid int
	gid int
}

func defaultRequiredOwner() fileOwner {
	return fileOwner{uid: 0, gid: 0}
}

func defaultRootOpenFile(root *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
	file, err := root.OpenFile(name, flag, perm)
	if err != nil {
		return nil, fmt.Errorf("open inside root: %w", err)
	}
	return file, nil
}

func defaultFileStat(file *os.File) (fs.FileInfo, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("fstat: %w", err)
	}
	return info, nil
}

func defaultStatSys(info fs.FileInfo) (*syscall.Stat_t, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok
}

var (
	requiredOwner = defaultRequiredOwner
	osOpenFile    = os.OpenFile
	openRoot      = os.OpenRoot
	rootClose     = (*os.Root).Close
	rootOpenFile  = defaultRootOpenFile
	fileStat      = defaultFileStat
	statSysFn     = defaultStatSys
)

func openTrustedDir(path string) (*os.File, *os.Root, error) {
	return openTrustedDirWithPolicy(path, defaultTrustPolicy)
}

func openTrustedDirWithPolicy(path string, policy trustPolicy) (*os.File, *os.Root, error) {
	cleanDir := filepath.Clean(path)
	dirFile, err := osOpenFile(cleanDir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil, fmt.Errorf("config directory %q must be a real directory and not a symlink: %w", cleanDir, err)
		}
		return nil, nil, fmt.Errorf("open config directory %q: %w", cleanDir, err)
	}

	dirInfo, err := fileStat(dirFile)
	if err != nil {
		return nil, nil, closeOnError(dirFile, cleanDir, fmt.Errorf("stat config directory %q: %w", cleanDir, err))
	}
	dirStat, err := verifyTrustedOwner("config directory", cleanDir, dirInfo, policy.dirMode, policy.dirDesc)
	if err != nil {
		return nil, nil, closeOnError(dirFile, cleanDir, err)
	}

	root, err := openRoot(cleanDir)
	if err != nil {
		return nil, nil, closeOnError(dirFile, cleanDir, fmt.Errorf("open config directory root %q: %w", cleanDir, err))
	}

	rootInfo, err := root.Stat(".")
	if err != nil {
		return nil, nil, closeDirAndRoot(dirFile, root, cleanDir, fmt.Errorf("stat config directory root %q: %w", cleanDir, err))
	}
	rootStat, err := verifyTrustedOwner("config directory", cleanDir, rootInfo, policy.dirMode, policy.dirDesc)
	if err != nil {
		return nil, nil, closeDirAndRoot(dirFile, root, cleanDir, err)
	}
	if rootStat.Dev != dirStat.Dev || rootStat.Ino != dirStat.Ino {
		return nil, nil, closeDirAndRoot(dirFile, root, cleanDir, fmt.Errorf("config directory %q changed during load", cleanDir))
	}
	return dirFile, root, nil
}

func closeOnError(file *os.File, path string, err error) error {
	if closeErr := file.Close(); closeErr != nil {
		return errors.Join(err, fmt.Errorf("close config directory %q: %w", path, closeErr))
	}
	return err
}

func closeDirAndRoot(dirFile *os.File, root *os.Root, path string, err error) error {
	if rootErr := rootClose(root); rootErr != nil {
		err = errors.Join(err, fmt.Errorf("close config directory root %q: %w", path, rootErr))
	}
	return closeOnError(dirFile, path, err)
}

func readTrustedFileFromDir(baseDir, name string) ([]byte, error) {
	return readTrustedFileFromDirWithPolicy(baseDir, name, defaultTrustPolicy)
}

func readTrustedFileFromDirWithPolicy(baseDir, name string, policy trustPolicy) (data []byte, err error) {
	cleanDir := filepath.Clean(baseDir)
	fullPath := filepath.Join(cleanDir, name)
	dirFile, root, err := openTrustedDirWithPolicy(cleanDir, policy)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = closeDirAndRoot(dirFile, root, cleanDir, err)
	}()

	file, lstatSys, err := openVerifiedRootFile(root, name, fullPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close config file %q: %w", fullPath, closeErr))
		}
	}()

	if verifyErr := verifyOpenedRegularFile(file, fullPath, lstatSys, policy); verifyErr != nil {
		return nil, verifyErr
	}
	return readBoundedConfig(file, fullPath)
}

func openVerifiedRootFile(root *os.Root, name, fullPath string) (*os.File, *syscall.Stat_t, error) {
	lstatInfo, err := root.Lstat(name)
	if err != nil {
		return nil, nil, fmt.Errorf("stat config file %q: %w", fullPath, err)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("config file %q must not be a symlink", fullPath)
	}
	if !lstatInfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("config file %q must be a regular file", fullPath)
	}
	lstatSys, ok := statSysFn(lstatInfo)
	if !ok || lstatSys == nil {
		return nil, nil, fmt.Errorf("config file %q missing ownership metadata", fullPath)
	}

	file, err := rootOpenFile(root, name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, fmt.Errorf("config file %q must not be a symlink: %w", fullPath, err)
		}
		return nil, nil, fmt.Errorf("open config file %q: %w", fullPath, err)
	}
	return file, lstatSys, nil
}

func verifyOpenedRegularFile(file *os.File, fullPath string, lstatSys *syscall.Stat_t, policy trustPolicy) error {
	openedInfo, err := fileStat(file)
	if err != nil {
		return fmt.Errorf("stat config file %q: %w", fullPath, err)
	}
	if !openedInfo.Mode().IsRegular() {
		return fmt.Errorf("config file %q must be a regular file", fullPath)
	}
	openedStat, ownerErr := verifyTrustedOwner("config file", fullPath, openedInfo, policy.fileMode, policy.fileDesc)
	if ownerErr != nil {
		return ownerErr
	}
	if openedStat.Dev != lstatSys.Dev || openedStat.Ino != lstatSys.Ino {
		return fmt.Errorf("config file %q changed during load", fullPath)
	}
	return nil
}

func readBoundedConfig(file *os.File, fullPath string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, maxConfigSize+1))
	if err != nil {
		return nil, fmt.Errorf("read config file %q: %w", fullPath, err)
	}
	if int64(len(data)) > maxConfigSize {
		return nil, fmt.Errorf("config file %q exceeds maximum size of %d bytes", fullPath, maxConfigSize)
	}
	return data, nil
}

func verifyTrustedOwner(label, path string, info fs.FileInfo, checkMode func(fs.FileMode) bool, wantDesc string) (*syscall.Stat_t, error) {
	stat, ok := statSysFn(info)
	if !ok || stat == nil {
		return nil, fmt.Errorf("%s %q missing ownership metadata", label, path)
	}

	owner := requiredOwner()
	if owner.uid < 0 || owner.gid < 0 || uint64(stat.Uid) != uint64(owner.uid) || uint64(stat.Gid) != uint64(owner.gid) {
		return nil, fmt.Errorf("%s %q owned by uid %d gid %d, expected uid %d gid %d", label, path, stat.Uid, stat.Gid, owner.uid, owner.gid)
	}
	if info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return nil, fmt.Errorf("%s %q must not have special permission bits", label, path)
	}
	if perm := info.Mode().Perm(); !checkMode(perm) {
		return nil, fmt.Errorf("%s %q has mode %04o, expected %s", label, path, perm, wantDesc)
	}
	return stat, nil
}
