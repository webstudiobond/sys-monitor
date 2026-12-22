// Package state persists the daemon position between restarts.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/atomicfile"
)

const (
	fileMode     = 0o600
	maxStateSize = 64 * 1024
)

// DefaultPath is where systemd keeps the state file of the daemon.
const DefaultPath = "/var/lib/sys-monitor/state.json"

var (
	stateMu         sync.Mutex
	errCorruptState = errors.New("state file is corrupt")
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
// entry, KernelCursor at the last fully handled kernel journal entry, SavedAt records when the
// daemon last wrote state, FailedUnits tracks reported failure keys for watched units across
// restarts, ReadOnlyMounts lists the mounts whose read-only state was reported and that have not
// turned writable again, BootID names the last boot whose change was reported, StoppedAt records a
// clean daemon stop that no later start has cleared, and RebootRequired tracks the last pending
// reboot alert for the running boot.
type State struct {
	SavedAt        time.Time           `json:"saved_at"`
	FailedUnits    map[string]string   `json:"failed_units,omitempty"`
	StoppedAt      *time.Time          `json:"stopped_at,omitempty"`
	RebootRequired *PendingRebootState `json:"reboot_required,omitempty"`
	Cursor         string              `json:"cursor"`
	KernelCursor   string              `json:"kernel_cursor,omitempty"`
	BootID         string              `json:"boot_id,omitempty"`
	ReadOnlyMounts []string            `json:"readonly_mounts,omitempty"`
}

// Load reads the state stored at path; a missing directory or file yields a fresh state because a
// first run has no saved position yet.
func Load(path string) (State, error) {
	stateMu.Lock()
	defer stateMu.Unlock()

	return loadState(path)
}

func loadState(path string) (State, error) {
	dir, name := split(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return State{}, nil
		}
		return State{}, fmt.Errorf("open state directory %q: %w", dir, err)
	}

	data, err := readLimitedFile(root, name, maxStateSize)
	if closeErr := root.Close(); err == nil {
		err = closeErr
	}
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("read state %q: %w", path, err)
	}

	var current State
	if err := json.Unmarshal(data, &current); err != nil {
		return State{}, fmt.Errorf("%w: decode state %q: %w", errCorruptState, path, err)
	}
	return current, nil
}

func readLimitedFile(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open state file: %w", err)
	}
	return readBounded(file, limit)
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
		return nil, fmt.Errorf("%w: state file exceeds maximum size of %d bytes", errCorruptState, limit)
	}
	return data, nil
}

// Save atomically replaces the state stored at path with current.
func Save(path string, current *State) error {
	stateMu.Lock()
	defer stateMu.Unlock()

	return saveState(path, current)
}

// Update serializes a read-modify-write update of the state stored at path, preserving fields not
// changed by mutate and resetting corrupt state files instead of failing permanently.
func Update(path string, mutate func(*State)) error {
	stateMu.Lock()
	defer stateMu.Unlock()

	current, err := loadState(path)
	if err != nil {
		if !errors.Is(err, errCorruptState) {
			return err
		}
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
