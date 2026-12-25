package load

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

const (
	maxProcFileBytes      = 128 * 1024
	maxLargeProcFileBytes = 8 * 1024 * 1024
	procDirBatchSize      = 1024
	maxSampledPIDs        = 16384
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

var (
	closeRoot     = (*os.Root).Close
	closeProcFile = (*os.File).Close
)

func (p *procfs) close() error {
	if err := closeRoot(p.root); err != nil {
		return fmt.Errorf("close proc filesystem: %w", err)
	}
	return nil
}

func procFileLimit(path string) int64 {
	switch path {
	case "stat", "diskstats", "net/dev":
		return maxLargeProcFileBytes
	default:
		return maxProcFileBytes
	}
}

func (p *procfs) readFile(path string) ([]byte, error) {
	file, err := p.root.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	limit := procFileLimit(path)
	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	closeErr := closeProcFile(file)
	if readErr != nil {
		return nil, fmt.Errorf("read %s: %w", path, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("read %s: close: %w", path, closeErr)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("read %s: exceeds maximum size of %d bytes", path, limit)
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

func (p *procfs) pids() (pids []int, truncated bool, err error) {
	dir, openErr := openRootDirectory(p.root)
	if openErr != nil {
		return nil, false, fmt.Errorf("list proc root: %w", openErr)
	}

	var readErr error
	for {
		entries, batchErr := dir.ReadDir(procDirBatchSize)
		for _, entry := range entries {
			pid, ok := processID(entry)
			if !ok {
				continue
			}
			if len(pids) >= maxSampledPIDs {
				truncated = true
				break
			}
			pids = append(pids, pid)
		}
		if truncated || errors.Is(batchErr, io.EOF) {
			break
		}
		if batchErr != nil {
			readErr = batchErr
			break
		}
	}
	closeErr := dir.Close()
	if readErr != nil {
		return nil, false, fmt.Errorf("list proc root: read entries: %w", readErr)
	}
	if closeErr != nil {
		return nil, false, fmt.Errorf("list proc root: close directory: %w", closeErr)
	}

	slices.Sort(pids)
	return pids, truncated, nil
}

func processID(entry fs.DirEntry) (int, bool) {
	name := entry.Name()
	if !entry.IsDir() || name == "" || name[0] == '0' {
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
