package state

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var stoppedFixture = time.Date(2026, time.March, 4, 5, 5, 0, 0, time.UTC)

var resumeFixture = time.Date(2026, time.March, 4, 5, 5, 30, 0, time.UTC)

var pendingFixture = PendingRebootState{
	ReportedAt: time.Date(2026, time.March, 4, 5, 4, 0, 0, time.UTC),
	BootID:     "11111111-2222-4333-8444-555555555555",
	Kernel:     "7.0.0-56-generic",
	Marker:     true,
}

var savedFixture = State{
	Cursor:         "s=5f1a;i=4c2;b=9d3;m=1a2;t=5e7;x=3c4",
	KernelCursor:   "s=2b7c;i=9e1;b=4d6",
	BootID:         "11111111-2222-4333-8444-555555555555",
	SavedAt:        time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC),
	StoppedAt:      &stoppedFixture,
	RebootRequired: &pendingFixture,
	AuditResumeAt:  &resumeFixture,
	FailedUnits:    map[string]string{"bro-full.service": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	ReadOnlyMounts: []string{"/", "/srv/data"},
}

func isZeroState(current *State) bool {
	return current.Cursor == "" && current.KernelCursor == "" && current.BootID == "" && current.StoppedAt == nil &&
		current.RebootRequired == nil && current.AuditResumeAt == nil && current.SavedAt.IsZero() &&
		len(current.FailedUnits) == 0 && len(current.ReadOnlyMounts) == 0
}

func TestLoadYieldsFreshStateWithoutFile(t *testing.T) {
	t.Parallel()

	current, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil || !isZeroState(&current) {
		t.Fatalf("expected a fresh state, got %+v, %v", current, err)
	}
}

func TestSaveThenLoadRoundTrip(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path, &savedFixture); err != nil {
		t.Fatalf("save state: %v", err)
	}

	current, err := Load(path)
	if err != nil || !current.SavedAt.Equal(savedFixture.SavedAt) || current.Cursor != savedFixture.Cursor ||
		current.KernelCursor != savedFixture.KernelCursor || current.BootID != savedFixture.BootID ||
		current.StoppedAt == nil || !current.StoppedAt.Equal(*savedFixture.StoppedAt) ||
		current.RebootRequired == nil || *current.RebootRequired != *savedFixture.RebootRequired ||
		current.AuditResumeAt == nil || !current.AuditResumeAt.Equal(*savedFixture.AuditResumeAt) ||
		!maps.Equal(current.FailedUnits, savedFixture.FailedUnits) ||
		!slices.Equal(current.ReadOnlyMounts, savedFixture.ReadOnlyMounts) {
		t.Fatalf("expected %+v, got %+v, %v", savedFixture, current, err)
	}
}

func TestSaveOmitsAnEmptyReadOnlyMountList(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path, &State{Cursor: "s=3"}); err != nil {
		t.Fatalf("save state: %v", err)
	}

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if text := string(data); strings.Contains(text, "readonly_mounts") {
		t.Fatalf("expected no read-only mounts to stay out of the state, got %s", text)
	}
}

func TestLoadAcceptsStateWithoutBootRecords(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"saved_at":"2026-03-04T05:06:07Z","cursor":"s=1"}`), fileMode); err != nil {
		t.Fatalf("write state: %v", err)
	}

	current, err := Load(path)
	if err != nil || current.BootID != "" || current.StoppedAt != nil || current.Cursor != "s=1" {
		t.Fatalf("expected a state without boot records, got %+v, %v", current, err)
	}
}

func TestSaveOmitsUnsetBootRecords(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path, &State{Cursor: "s=2"}); err != nil {
		t.Fatalf("save state: %v", err)
	}

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if text := string(data); strings.Contains(text, "boot_id") || strings.Contains(text, "stopped_at") || strings.Contains(text, "reboot_required") {
		t.Fatalf("expected unset boot records to stay out of the state, got %s", text)
	}
}

func TestSaveOmitsAnUnsetAuditResume(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path, &State{Cursor: "s=9", SavedAt: savedFixture.SavedAt}); err != nil {
		t.Fatalf("save state: %v", err)
	}

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if text := string(data); strings.Contains(text, "audit_resume_at") {
		t.Fatalf("expected an unset resume time to stay out of the state, got %s", text)
	}

	current, err := Load(path)
	if err != nil || current.AuditResumeAt != nil || current.Cursor != "s=9" {
		t.Fatalf("expected a state without a resume time, got %+v, %v", current, err)
	}
}

func TestSaveReplacesPreviousState(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	for _, cursor := range []string{"first", "second-position"} {
		if err := Save(path, &State{Cursor: cursor}); err != nil {
			t.Fatalf("save state: %v", err)
		}
	}

	current, err := Load(path)
	if err != nil || current.Cursor != "second-position" {
		t.Fatalf("expected the last write to win, got %+v, %v", current, err)
	}
}

func TestSaveKeepsStateOwnerOnly(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Save(path, &savedFixture); err != nil {
		t.Fatalf("save state: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state: %v", err)
	}
	if got := info.Mode().Perm(); got != fileMode {
		t.Fatalf("expected mode %o, got %o", fileMode, got)
	}
}

func TestSaveFailsWithoutDirectory(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "absent", "state.json")
	if err := Save(path, &savedFixture); err == nil {
		t.Fatal("expected the missing state directory to surface")
	}
}

func TestSaveRejectsUnrepresentableTime(t *testing.T) {
	t.Parallel()

	unrepresentable := State{SavedAt: time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)}
	if err := Save(filepath.Join(t.TempDir(), "state.json"), &unrepresentable); err == nil {
		t.Fatal("expected a year outside the JSON range to surface")
	}
}

func TestSaveRejectsOversizedState(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"cursor":"kept"}`), fileMode); err != nil {
		t.Fatalf("write state: %v", err)
	}

	mounts := make([]string, 3000)
	for i := range mounts {
		mounts[i] = "/srv/example/mount-" + strconv.Itoa(i)
	}
	if err := Save(path, &State{ReadOnlyMounts: mounts}); err == nil || !strings.Contains(err.Error(), "exceed the maximum size") {
		t.Fatalf("expected Save to reject the oversized state, got %v", err)
	}
	if err := Update(path, func(current *State) { current.ReadOnlyMounts = mounts }); err == nil ||
		!strings.Contains(err.Error(), "exceed the maximum size") {
		t.Fatalf("expected Update to reject the oversized state, got %v", err)
	}

	current, err := Load(path)
	if err != nil || current.Cursor != "kept" {
		t.Fatalf("expected the previous state to stay intact, got %+v, %v", current, err)
	}
}

func TestLoadRejectsBrokenState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "truncated json", raw: `{"cursor":"`},
		{name: "wrong field type", raw: `{"cursor":17}`},
		{name: "empty file", raw: ""},
		{name: "null document", raw: "null"},
		{name: "padded null document", raw: " null\n"},
		{name: "array", raw: `[]`},
		{name: "string", raw: `"text"`},
		{name: "number", raw: "17"},
		{name: "boolean", raw: "true"},
		{name: "trailing data", raw: `{"cursor":"x"} trailing`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(tc.raw), fileMode); err != nil {
				t.Fatalf("write state: %v", err)
			}
			if _, err := Load(path); err == nil || !errors.Is(err, errCorruptState) {
				t.Fatalf("expected the broken state to surface as corrupt, got %v", err)
			}
		})
	}
}

func TestLoadRejectsSpecialStateFiles(t *testing.T) {
	t.Parallel()

	for _, tc := range specialStateFiles() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "state.json")
			if err := tc.plant(t, path); err != nil {
				t.Fatalf("plant the state file: %v", err)
			}
			_, err := Load(path)
			assertRefusedStateFile(t, err)
		})
	}
}

func TestLoadRefusesSocket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(shortStateDirectory(t), "state.json")
	listenOnStateSocket(t, path)

	_, err := Load(path)
	assertRefusedStateFile(t, err)
	if !strings.Contains(err.Error(), "found a special file") {
		t.Fatalf("expected the socket to be named in the error, got %v", err)
	}
	err = Update(path, func(current *State) { current.Cursor = "ignored" })
	assertRefusedStateFile(t, err)
}

func TestLoadReturnsAtOnceOnFifo(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := createFifo(t, path); err != nil {
		t.Fatalf("plant the fifo: %v", err)
	}

	refused := make(chan error, 1)
	go func() {
		_, err := Load(path)
		refused <- err
	}()
	select {
	case err := <-refused:
		assertRefusedStateFile(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Load is still blocked on the fifo after five seconds")
	}

	unrelated := make(chan error, 1)
	go func() {
		_, err := Load(filepath.Join(t.TempDir(), "state.json"))
		unrelated <- err
	}()
	select {
	case err := <-unrelated:
		if err != nil {
			t.Fatalf("expected an unrelated load to succeed, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the state mutex is still held after the refused load")
	}
}

func TestLoadRefusesSymlinkedStateDirectory(t *testing.T) {
	t.Parallel()

	link, target := symlinkedStateDirectory(t)
	path := filepath.Join(link, "state.json")

	_, err := Load(path)
	assertRefusedSymlinkedDirectory(t, err)
	err = Update(path, func(current *State) { current.Cursor = "written" })
	assertRefusedSymlinkedDirectory(t, err)
	assertNoEntries(t, target)
}

func TestUpdateLeavesSpecialStateFileAlone(t *testing.T) {
	t.Parallel()

	for _, tc := range specialStateFiles() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "state.json")
			if err := tc.plant(t, path); err != nil {
				t.Fatalf("plant the state file: %v", err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatalf("stat the planted state file: %v", err)
			}

			err = Update(path, func(current *State) { current.Cursor = "written" })
			assertRefusedStateFile(t, err)

			after, err := os.Lstat(path)
			if err != nil || after.Mode()&fs.ModeType != before.Mode()&fs.ModeType {
				t.Fatalf("expected the state file to keep its type, got %v (%v)", after, err)
			}
			if data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "other.json"))); err == nil && string(data) != `{"cursor":"other"}` {
				t.Fatalf("expected the symlink target to stay untouched, got %q", data)
			}
			for _, entry := range leftoverPartFiles(t, dir) {
				t.Errorf("unexpected leftover temporary file %q", entry)
			}
		})
	}
}

func TestLoadDetectsStateFileSwap(t *testing.T) {
	tests := []struct {
		opened func(t *testing.T) *os.File
		name   string
	}{
		{name: "another regular file", opened: openOtherStateFile},
		{name: "named pipe", opened: openOtherFifo},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(`{"cursor":"seen"}`), fileMode); err != nil {
				t.Fatalf("write state: %v", err)
			}
			seen, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat state: %v", err)
			}
			opened := tc.opened(t)
			swapSeam(t, &rootLstat, stateFileStub{info: seen}.lstat)
			swapSeam(t, &rootOpenFile, stateFileStub{opened: opened}.open)

			_, err = Load(path)
			if err == nil || !strings.Contains(err.Error(), "state file changed during load") {
				t.Fatalf("expected the swapped state file to be refused, got %v", err)
			}
			if err := opened.Close(); !errors.Is(err, fs.ErrClosed) {
				t.Fatalf("expected the opened file to be closed, got %v", err)
			}
		})
	}
}

func TestLoadSurfacesFileFailures(t *testing.T) {
	tests := []struct {
		stub    func(t *testing.T)
		wantErr error
		name    string
		want    []string
	}{
		{
			name:    "stat fails",
			stub:    func(t *testing.T) { swapSeam(t, &rootLstat, failLstat) },
			wantErr: errSimulatedStat,
			want:    []string{"stat state file"},
		},
		{
			name:    "open fails",
			stub:    func(t *testing.T) { swapSeam(t, &rootOpenFile, openStateFailure(errSimulatedOpen)) },
			wantErr: errSimulatedOpen,
			want:    []string{"open state file"},
		},
		{
			name:    "file vanishes before the open",
			stub:    func(t *testing.T) { swapSeam(t, &rootOpenFile, openStateFailure(fs.ErrNotExist)) },
			wantErr: fs.ErrNotExist,
			want:    []string{"open state file"},
		},
		{
			name:    "stat of the opened file fails",
			stub:    func(t *testing.T) { swapSeam(t, &fileStat, failFileStat) },
			wantErr: errSimulatedStat,
			want:    []string{"stat state file"},
		},
		{
			name: "stat and close of the opened file fail",
			stub: func(t *testing.T) {
				swapSeam(t, &fileStat, failFileStat)
				swapSeam(t, &fileClose, (&closeStub{failsOn: 1}).close)
			},
			wantErr: errSimulatedStat,
			want:    []string{errSimulatedStat.Error(), errSimulatedClose.Error()},
		},
		{
			name:    "close of the state directory fails",
			stub:    func(t *testing.T) { swapSeam(t, &rootClose, failRootClose) },
			wantErr: errSimulatedClose,
			want:    []string{"read state"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.stub(t)

			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(`{"cursor":"kept"}`), fileMode); err != nil {
				t.Fatalf("write state: %v", err)
			}
			_, err := Load(path)
			if err == nil || !containsAll(err.Error(), tc.want...) || !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v carrying %v, got %v", tc.wantErr, tc.want, err)
			}
		})
	}
}

func TestLoadLeavesNoDescriptors(t *testing.T) {
	valid := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(valid, []byte(`{"cursor":"kept"}`), fileMode); err != nil {
		t.Fatalf("write state: %v", err)
	}
	fifo := filepath.Join(t.TempDir(), "state.json")
	if err := createFifo(t, fifo); err != nil {
		t.Fatalf("plant the fifo: %v", err)
	}
	directory := filepath.Join(t.TempDir(), "state.json")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatalf("plant the directory: %v", err)
	}
	link := filepath.Join(t.TempDir(), "state.json")
	if err := plantDanglingSymlink(t, link); err != nil {
		t.Fatalf("plant the symlink: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "state.json")

	before := openStateDescriptors(t)
	for range 20 {
		refused := 0
		for _, path := range []string{valid, fifo, directory, link, missing} {
			if _, err := Load(path); err != nil {
				refused++
			}
		}
		if refused != 3 {
			t.Fatalf("expected the fifo, the directory, and the symlink to be refused, got %d refusals", refused)
		}
	}
	if after := openStateDescriptors(t); after != before {
		t.Fatalf("expected no descriptor leak, had %d open descriptors before and %d after", before, after)
	}
}

func TestLoadYieldsFreshStateWithoutDirectory(t *testing.T) {
	t.Parallel()

	current, err := Load(filepath.Join(t.TempDir(), "absent", "state.json"))
	if err != nil || !isZeroState(&current) {
		t.Fatalf("expected a fresh state without directory, got %+v, %v", current, err)
	}
}

func TestLoadFailsWhenParentIsNotADirectory(t *testing.T) {
	t.Parallel()

	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), fileMode); err != nil {
		t.Fatalf("write marker file: %v", err)
	}
	if _, err := Load(filepath.Join(filePath, "state.json")); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected directory open failure, got %v", err)
	}
}

func TestLoadRejectsOversizedState(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	oversized := bytes.Repeat([]byte(" "), maxStateSize+1)
	if err := os.WriteFile(path, oversized, fileMode); err != nil {
		t.Fatalf("write oversized state: %v", err)
	}
	err := func() error {
		_, loadErr := Load(path)
		return loadErr
	}()
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected oversized state error, got %v", err)
	}
}

func TestLoadAcceptsRelativePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	if err := Save("state.json", &savedFixture); err != nil {
		t.Fatalf("save state: %v", err)
	}
	current, err := Load("state.json")
	if err != nil || current.Cursor != savedFixture.Cursor {
		t.Fatalf("expected %+v, got %+v, %v", savedFixture, current, err)
	}
}

func TestUpdatePreservesUntouchedFields(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	savedAt := time.Date(2026, time.April, 2, 10, 0, 0, 0, time.UTC)
	stoppedAt := savedAt.Add(-time.Minute)

	if err := Update(path, func(current *State) {
		current.Cursor = "cursor-initial"
		current.SavedAt = savedAt
		current.BootID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		current.StoppedAt = &stoppedAt
	}); err != nil {
		t.Fatalf("update cursor: %v", err)
	}

	if err := Update(path, func(current *State) {
		current.FailedUnits = map[string]string{"docker.service": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	}); err != nil {
		t.Fatalf("update failed units: %v", err)
	}

	if err := Update(path, func(current *State) {
		current.Cursor = "cursor-next"
		current.SavedAt = savedAt.Add(time.Minute)
	}); err != nil {
		t.Fatalf("update cursor again: %v", err)
	}

	reported := []string{"/var/log"}
	if err := Update(path, func(current *State) {
		current.ReadOnlyMounts = reported
	}); err != nil {
		t.Fatalf("update read-only mounts: %v", err)
	}

	if err := Update(path, func(current *State) {
		current.FailedUnits = nil
	}); err != nil {
		t.Fatalf("clear failed units: %v", err)
	}

	current, err := Load(path)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if current.Cursor != "cursor-next" || !current.SavedAt.Equal(savedAt.Add(time.Minute)) {
		t.Fatalf("expected updated cursor/savedAt, got %+v", current)
	}
	if current.BootID != "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" || current.StoppedAt == nil || !current.StoppedAt.Equal(stoppedAt) {
		t.Fatalf("expected the boot records to be preserved, got %+v", current)
	}
	if !slices.Equal(current.ReadOnlyMounts, reported) {
		t.Fatalf("expected ReadOnlyMounts to be preserved, got %+v", current)
	}
	if len(current.FailedUnits) != 0 {
		t.Fatalf("expected the cleared failed units to stay cleared, got %+v", current.FailedUnits)
	}
}

func TestUpdatePreservesAndClearsPendingReboot(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Update(path, func(current *State) {
		current.RebootRequired = &pendingFixture
	}); err != nil {
		t.Fatalf("set pending reboot: %v", err)
	}
	if err := Update(path, func(current *State) {
		current.Cursor = "after-pending"
	}); err != nil {
		t.Fatalf("update cursor: %v", err)
	}
	loaded, err := Load(path)
	if err != nil || loaded.RebootRequired == nil || *loaded.RebootRequired != pendingFixture {
		t.Fatalf("expected RebootRequired to be preserved, got %+v, %v", loaded.RebootRequired, err)
	}
	if clearErr := Update(path, func(current *State) {
		current.RebootRequired = nil
	}); clearErr != nil {
		t.Fatalf("clear pending reboot: %v", clearErr)
	}
	cleared, err := Load(path)
	if err != nil || cleared.RebootRequired != nil {
		t.Fatalf("expected RebootRequired to be cleared, got %+v, %v", cleared.RebootRequired, err)
	}
}

func TestUpdatePreservesAndClearsAuditResume(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	if err := Update(path, func(current *State) {
		current.AuditResumeAt = &resumeFixture
	}); err != nil {
		t.Fatalf("set resume time: %v", err)
	}
	if err := Update(path, func(current *State) {
		current.KernelCursor = "s=kernel"
	}); err != nil {
		t.Fatalf("update kernel cursor: %v", err)
	}
	loaded, err := Load(path)
	if err != nil || loaded.AuditResumeAt == nil || !loaded.AuditResumeAt.Equal(resumeFixture) {
		t.Fatalf("expected AuditResumeAt to be preserved, got %v, %v", loaded.AuditResumeAt, err)
	}
	if clearErr := Update(path, func(current *State) {
		current.AuditResumeAt = nil
	}); clearErr != nil {
		t.Fatalf("clear resume time: %v", clearErr)
	}
	cleared, err := Load(path)
	if err != nil || cleared.AuditResumeAt != nil {
		t.Fatalf("expected AuditResumeAt to be cleared, got %v, %v", cleared.AuditResumeAt, err)
	}
}

func TestUpdateConcurrentSerializesFields(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.json")
	savedAt := time.Date(2026, time.May, 3, 8, 30, 0, 0, time.UTC)

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 25 {
			if err := Update(path, func(current *State) {
				current.Cursor = "concurrent-cursor"
				current.SavedAt = savedAt
			}); err != nil {
				t.Errorf("concurrent cursor update: %v", err)
			}
		}
	})
	wg.Go(func() {
		for range 25 {
			if err := Update(path, func(current *State) {
				current.FailedUnits = map[string]string{"app.service": "cccccccccccccccccccccccccccccccc"}
			}); err != nil {
				t.Errorf("concurrent unit update: %v", err)
			}
		}
	})
	wg.Wait()

	current, err := Load(path)
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	if current.Cursor != "concurrent-cursor" || current.FailedUnits["app.service"] != "cccccccccccccccccccccccccccccccc" {
		t.Fatalf("expected both concurrent updates to persist, got %+v", current)
	}
}

func TestUpdateSelfHealsCorruptStateAndFailsOnInvalidParent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("{corrupt"), fileMode); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	if err := Update(path, func(current *State) {
		current.FailedUnits = map[string]string{"recovered.service": "dddddddddddddddddddddddddddddddd"}
	}); err != nil {
		t.Fatalf("expected Update to heal corrupt state, got %v", err)
	}
	healed, err := Load(path)
	if err != nil || healed.FailedUnits["recovered.service"] != "dddddddddddddddddddddddddddddddd" {
		t.Fatalf("expected healed state, got %+v, %v", healed, err)
	}

	notDir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), fileMode); err != nil {
		t.Fatalf("write marker file: %v", err)
	}
	if err := Update(filepath.Join(notDir, "state.json"), nil); err == nil {
		t.Fatal("expected invalid parent error from Update")
	}
}

func TestUpdateWarnsWhenResettingCorruptState(t *testing.T) {
	logs := useRecordedLog(t)
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{corrupt"), fileMode); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}

	if err := Update(path, func(current *State) { current.Cursor = "reset" }); err != nil {
		t.Fatalf("expected Update to heal the corrupt state, got %v", err)
	}
	if !containsAll(logs.String(), "state file is corrupt, resetting it", "path="+path) {
		t.Fatalf("expected the reset to be logged, got %q", logs.String())
	}

	healed, err := Load(path)
	if err != nil || healed.Cursor != "reset" {
		t.Fatalf("expected the healed state, got %+v, %v", healed, err)
	}
}

type stateReadCloser struct {
	reader   io.Reader
	closeErr error
}

func (s *stateReadCloser) Read(p []byte) (int, error) {
	return s.reader.Read(p)
}

func (s *stateReadCloser) Close() error {
	return s.closeErr
}

type stateFailingReader struct {
	err error
}

func (r stateFailingReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestReadBoundedHandlesReadCloseAndLimitErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		rc      io.ReadCloser
		want    string
		wantErr string
	}{
		{
			name: "valid content",
			rc:   &stateReadCloser{reader: strings.NewReader(`{"a":1}`)},
			want: `{"a":1}`,
		},
		{
			name:    "read failure",
			rc:      &stateReadCloser{reader: stateFailingReader{err: errors.New("state read boom")}},
			wantErr: "read state file: state read boom",
		},
		{
			name:    "close failure",
			rc:      &stateReadCloser{reader: strings.NewReader("{}"), closeErr: errors.New("state close boom")},
			wantErr: "close state file: state close boom",
		},
		{
			name:    "exceeds limit",
			rc:      &stateReadCloser{reader: strings.NewReader("12345678901")},
			wantErr: "exceeds maximum size",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := readBounded(tc.rc, 10)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("expected %q without error, got %q, %v", tc.want, got, err)
			}
		})
	}
}
