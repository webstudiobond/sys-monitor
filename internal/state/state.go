// Package state persists the daemon position between restarts.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/atomicfile"
)

const (
	fileMode     = 0o600
	maxStateSize = 64 * 1024
)

// DefaultPath is where systemd keeps the state file of the daemon.
const DefaultPath = "/var/lib/sys-monitor/state.json"

// ErrCorrupt reports that the on-disk state file contains invalid JSON, null, or exceeds the size
// limit, distinguishing permanent data corruption from transient I/O errors or non-regular files.
var ErrCorrupt = errors.New("state file is corrupt")

var stateMu sync.Mutex

var (
	fileClose    = (*os.File).Close
	fileStat     = (*os.File).Stat
	rootClose    = (*os.Root).Close
	rootLstat    = (*os.Root).Lstat
	rootOpenFile = (*os.Root).OpenFile
)

// PendingRebootState records the last pending reboot alert so daemon restarts do not repeat it
// within the same boot until the reminder cooldown passes or a newer kernel arrives.
type PendingRebootState struct {
	ReportedAt time.Time `json:"reported_at"`
	BootID     string    `json:"boot_id"`
	Kernel     string    `json:"kernel,omitempty"`
	Marker     bool      `json:"marker,omitempty"`
}

// State is the durable position of monitors: Cursor points at the last fully handled SSH journal
// entry, AuditResumeAt is where the SSH journal is read from while Cursor is empty or proves
// unusable and logins are still owed, KernelCursor at the last fully handled kernel journal entry,
// SavedAt records when the daemon last wrote state, FailedUnits tracks reported failure keys for
// watched units across restarts, ReadOnlyMounts lists the mounts whose read-only state was reported
// and that have not turned writable again, BootID names the last boot whose change was reported,
// StoppedAt records a clean daemon stop that no later start has cleared, and RebootRequired tracks
// the last pending reboot alert for the running boot.
type State struct {
	SavedAt        time.Time           `json:"saved_at"`
	FailedUnits    map[string]string   `json:"failed_units,omitempty"`
	StoppedAt      *time.Time          `json:"stopped_at,omitempty"`
	RebootRequired *PendingRebootState `json:"reboot_required,omitempty"`
	Cursor         string              `json:"cursor"`
	AuditResumeAt  *time.Time          `json:"audit_resume_at,omitempty"`
	KernelCursor   string              `json:"kernel_cursor,omitempty"`
	BootID         string              `json:"boot_id,omitempty"`
	ReadOnlyMounts []string            `json:"readonly_mounts,omitempty"`
}

// Load reads the state stored at path; a missing directory or file yields a fresh state because a
// first run has no saved position yet. A state file that is a symlink or another special file is an
// error rather than a fresh state, so that a replaced file never passes unnoticed.
func Load(path string) (State, error) {
	stateMu.Lock()
	defer stateMu.Unlock()

	return loadState(path)
}

func loadState(path string) (State, error) {
	dir, name := split(path)
	root, err := atomicfile.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return State{}, nil
		}
		return State{}, fmt.Errorf("open state directory %q: %w", dir, err)
	}

	data, exists, err := readState(root, name)
	if closeErr := rootClose(root); err == nil {
		err = closeErr
	}
	if err != nil {
		if errors.Is(err, ErrCorrupt) {
			return State{}, err
		}
		return State{}, fmt.Errorf("read state %q: %w", path, err)
	}
	if !exists {
		return State{}, nil
	}
	return decodeState(path, data)
}

func readState(root *os.Root, name string) (data []byte, exists bool, err error) {
	info, err := rootLstat(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat state file: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("state file must be a regular file and not a symlink, found %s", describeFileType(info.Mode()))
	}

	file, err := rootOpenFile(root, name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, fmt.Errorf("open state file: %w", err)
	}
	if verifyErr := verifyStateFile(file, info); verifyErr != nil {
		return nil, false, closeStateFile(file, verifyErr)
	}

	data, err = readBounded(file, maxStateSize)
	return data, true, err
}

func describeFileType(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "a symlink"
	case mode.IsDir():
		return "a directory"
	case mode&fs.ModeNamedPipe != 0:
		return "a named pipe"
	default:
		return "a special file"
	}
}

func verifyStateFile(file *os.File, expected fs.FileInfo) error {
	opened, err := fileStat(file)
	if err != nil {
		return fmt.Errorf("stat state file: %w", err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(expected, opened) {
		return errors.New("state file changed during load")
	}
	return nil
}

func closeStateFile(file *os.File, err error) error {
	if closeErr := fileClose(file); closeErr != nil {
		return errors.Join(err, fmt.Errorf("close state file: %w", closeErr))
	}
	return err
}

func readBounded(file io.ReadCloser, limit int64) ([]byte, error) {
	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read state file: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close state file: %w", closeErr)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: state file exceeds maximum size of %d bytes", ErrCorrupt, limit)
	}
	return data, nil
}

func decodeState(path string, data []byte) (State, error) {
	var current *State
	if err := json.Unmarshal(data, &current); err != nil {
		return State{}, fmt.Errorf("%w: decode state %q: %w", ErrCorrupt, path, err)
	}
	if current == nil {
		return State{}, fmt.Errorf("%w: decode state %q: null is not a state", ErrCorrupt, path)
	}
	return *current, nil
}

// Save atomically replaces the state stored at path with current.
func Save(path string, current *State) error {
	stateMu.Lock()
	defer stateMu.Unlock()

	return saveState(path, current)
}

// Update serializes a read-modify-write update of the state stored at path, preserving fields not
// changed by mutate. A corrupt state file is reset with a warning instead of failing permanently,
// while a state file that is a symlink or another special file is never replaced.
func Update(path string, mutate func(*State)) error {
	stateMu.Lock()
	defer stateMu.Unlock()

	current, err := loadState(path)
	if err != nil {
		if !errors.Is(err, ErrCorrupt) {
			return err
		}
		slog.Warn("state file is corrupt, resetting it", "path", path, "error", err)
		current = State{}
	}
	if mutate != nil {
		mutate(&current)
	}
	return saveState(path, &current)
}

func saveState(path string, current *State) error {
	data, err := json.Marshal(current)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	if len(data) > maxStateSize {
		return fmt.Errorf("encode state: %d bytes exceed the maximum size of %d bytes", len(data), maxStateSize)
	}
	dir, name := split(path)
	if err := atomicfile.Write(dir, name, data, fileMode); err != nil {
		return fmt.Errorf("save state %q: %w", path, err)
	}
	return nil
}

func split(path string) (dir, name string) {
	dir, name = filepath.Split(filepath.Clean(path))
	if dir == "" {
		dir = "."
	}
	return dir, name
}
