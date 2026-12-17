package load

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

type procfs struct {
	root *os.Root
}

func openProc(dir string) (*procfs, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open proc filesystem %s: %w", dir, err)
	}
	return &procfs{root: root}, nil
}

var closeRoot = (*os.Root).Close

func (p *procfs) close() error {
	if err := closeRoot(p.root); err != nil {
		return fmt.Errorf("close proc filesystem: %w", err)
	}
	return nil
}

func (p *procfs) readFile(path string) ([]byte, error) {
	data, err := p.root.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

func (p *procfs) readOptional(path string) ([]byte, bool) {
	data, err := p.readFile(path)
	return data, err == nil
}

func defaultOpenRootDirectory(root *os.Root) (fs.ReadDirFile, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open the directory: %w", err)
	}
	return dir, nil
}

var openRootDirectory = defaultOpenRootDirectory

func (p *procfs) pids() ([]int, error) {
	dir, err := openRootDirectory(p.root)
	if err != nil {
		return nil, fmt.Errorf("list proc root: %w", err)
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return nil, fmt.Errorf("list proc root: read entries: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("list proc root: close directory: %w", closeErr)
	}

	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if pid, ok := processID(entry); ok {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids, nil
}

func processID(entry fs.DirEntry) (int, bool) {
	name := entry.Name()
	if !entry.IsDir() || name == "" {
		return 0, false
	}
	for _, char := range name {
		if char < '0' || char > '9' {
			return 0, false
		}
	}
	pid, err := strconv.Atoi(name)
	return pid, err == nil
}

func parseCounter(field string) (uint64, bool) {
	value, err := strconv.ParseUint(field, 10, 64)
	return value, err == nil
}

func parseKilobytes(raw string) (uint64, bool) {
	fields := strings.Fields(raw)
	if len(fields) != 2 || fields[1] != "kB" {
		return 0, false
	}
	return parseCounter(fields[0])
}
