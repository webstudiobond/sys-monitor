package load

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const (
	loadavgFixture = "4.25 3.10 1.80 2/250 12345\n"
	lowLoadavg     = "0.15 0.10 0.05 1/123 456\n"
	highLoadavg    = "8.00 7.00 6.00 1/1 1\n"

	statFirst = `cpu  100 0 50 800 20 0 10 0 0 0
cpu0 50 0 25 400 10 0 5 0 0 0
intr 12345
procs_running 3
procs_blocked 1
`
	statSecond = `cpu  200 0 100 900 60 0 20 0 0 0
cpu0 100 0 50 450 30 0 10 0 0 0
intr 23456
procs_running 4
procs_blocked 2
`

	diskFirst = `8       0 sda 1000 10 20000 500 500 5 10000 250 0 200 0 0 0 0
8       1 sda1 500 5 10000 250 250 3 5000 125 0 100 0 0 0 0
253     0 dm-0 400 2 9000 200 300 1 8000 150 0 80 0 0 0 0
`
	diskSecond = `8       0 sda 1024 10 21024 500 512 5 10512 250 0 200 0 0 0 0
8       1 sda1 500 5 10000 250 250 3 5000 125 0 100 0 0 0 0
253     0 dm-0 400 2 9000 200 300 1 8000 150 0 80 0 0 0 0
`

	netFirst = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 1000 10 0 0 0 0 0 0 500 5 0 0 0 0 0 0
  eth0: 2000000 20 0 0 0 0 0 0 1000500 15 0 0 0 0 0 0
`
	netSecond = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 1000 10 0 0 0 0 0 0 500 5 0 0 0 0 0 0
  eth0: 2250000 22 0 0 0 0 0 0 1513000 16 0 0 0 0 0 0
`

	meminfoFixture = `MemTotal:       16777216 kB
MemFree:        2097152 kB
MemAvailable:   8388608 kB
Buffers:         262144 kB
Cached:         4194304 kB
SwapCached:            0 kB
SReclaimable:    262144 kB
SwapTotal:       2097152 kB
SwapFree:        1992294 kB
`

	pressureCPU    = "some avg10=25.00 avg60=6.00 avg300=1.00 total=123456\n"
	pressureIO     = "some avg10=30.00 avg60=8.00 avg300=2.00 total=2345\nfull avg10=12.00 avg60=3.00 avg300=1.00 total=3456\n"
	pressureMemory = "some avg10=15.00 avg60=7.00 avg300=1.00 total=4567\nfull avg10=2.00 avg60=1.00 avg300=0.00 total=567\n"
	pressureFading = "some avg10=25.00 avg60=1.00 avg300=0.00 total=1\n"
	pressureMild   = "some avg10=10.00 avg60=9.00 avg300=0.00 total=1\n"
	pressureSevere = "some avg10=90.00 avg60=80.00 avg300=70.00 total=1\n"

	initStatus   = "Name:\tsystemd\nState:\tS (sleeping)\nUid:\t0\t0\t0\t0\nVmSize:\t  200000 kB\nVmRSS:\t   15000 kB\n"
	workerStatus = "Name:\tphp-fpm\nState:\tS (sleeping)\nUid:\t33\t33\t33\t0\nVmSize:\t  4000000 kB\nVmRSS:\t   200000 kB\n"
	kernelStatus = "Name:\tkworker/0:1\nState:\tS (sleeping)\nUid:\t0\t0\t0\t0\n"
	vanishedStat = "not a process stat line\n"
	failedOutput = "● alpha.service loaded failed failed Alpha API\n  beta.socket loaded failed waiting Beta socket\n"

	workerUID = 33
)

var reportTimePattern = regexp.MustCompile(`^Time: \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)

const topSummary = `Top Processes:
1. 100.0% CPU | 195M (1.2%) | www-data | php-fpm [php8.3-fpm.service] (pid 421)
2. 5.0% CPU | 15M (0.1%) | root | systemd (pid 1)
3. 1.0% CPU | 0K (0.0%) | root | kworker/0:1 (pid 777)`

const reportTail = `Load Avg: 4.25, 3.10, 1.80
Procs: 4 running, 2 blocked
CPU: 53.3%
Memory: 8.00 GB / 16.00 GB (50.0%)
Swap: 0.10 GB / 2.00 GB (5.0%)
Disk I/O: Read 0.50 MB/s, Write 0.25 MB/s
Network: In 2.00 Mbps, Out 4.10 Mbps
FS /: 12.50 GB free (42% used)
Failed Services: alpha.service, beta.socket

PSI (10s / 60s avg):
CPU some: 25.00% / 6.00%
IO some: 30.00% / 8.00%
IO full: 12.00% / 3.00%
Mem some: 15.00% / 7.00%
Mem full: 2.00% / 1.00%

` + topSummary

func writeProc(t *testing.T, dir, path, content string) {
	t.Helper()

	full := filepath.Join(dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("create proc directory %s: %v", path, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write proc file %s: %v", path, err)
	}
}

func writeProcess(t *testing.T, dir string, pid int, stat, status, cgroup string) {
	t.Helper()

	base := strconv.Itoa(pid)
	writeProc(t, dir, base+"/stat", stat)
	writeProc(t, dir, base+"/status", status)
	if cgroup != "" {
		writeProc(t, dir, base+"/cgroup", cgroup)
	}
}

func processStatLine(pid int, name, state string, userTime, systemTime, startTime uint64) string {
	fields := []string{
		strconv.Itoa(pid), "(" + name + ")", state, "0", "1", "1", "0", "-1", "4194560", "10", "0", "1", "0",
		strconv.FormatUint(userTime, 10), strconv.FormatUint(systemTime, 10), "0", "0", "20", "0", "4", "0",
		strconv.FormatUint(startTime, 10), "100000",
	}
	return strings.Join(fields, " ") + "\n"
}

func procFixture(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	writeProc(t, dir, "loadavg", loadavgFixture)
	writeProc(t, dir, "stat", statFirst)
	writeProc(t, dir, "meminfo", meminfoFixture)
	writeProc(t, dir, "diskstats", diskFirst)
	writeProc(t, dir, "net/dev", netFirst)
	writeProc(t, dir, "pressure/cpu", pressureCPU)
	writeProc(t, dir, "pressure/io", pressureIO)
	writeProc(t, dir, "pressure/memory", pressureMemory)
	writeProc(t, dir, "acpi/version", "20260101")
	writeProcess(t, dir, 1, processStatLine(1, "systemd", "S", 1500, 500, 50), initStatus, "0::/init.scope\n")
	writeProcess(t, dir, 421, processStatLine(421, "php-fpm: pool www", "S", 100, 100, 90000), workerStatus, "0::/system.slice/php8.3-fpm.service\n")
	writeProcess(t, dir, 512, processStatLine(512, "exiting", "S", 900, 0, 70000), workerStatus, "")
	writeProcess(t, dir, 640, processStatLine(640, "recycled", "S", 10, 0, 10), workerStatus, "")
	writeProcess(t, dir, 777, processStatLine(777, "kworker/0:1", "S", 5, 0, 5000), kernelStatus, "")
	writeProc(t, dir, "421/cmdline", "/usr/sbin/php-fpm\x00--secret=top-secret-password\x00")
	return dir
}

func writeSecondSample(t *testing.T, dir string) {
	t.Helper()

	writeProc(t, dir, "stat", statSecond)
	writeProc(t, dir, "diskstats", diskSecond)
	writeProc(t, dir, "net/dev", netSecond)
	writeProc(t, dir, "1/stat", processStatLine(1, "systemd", "S", 1515, 500, 50))
	writeProc(t, dir, "421/stat", processStatLine(421, "php-fpm: pool www", "S", 400, 100, 90000))
	writeProc(t, dir, "512/stat", vanishedStat)
	writeProc(t, dir, "640/stat", processStatLine(640, "recycled", "S", 10, 0, 11))
	writeProc(t, dir, "777/stat", processStatLine(777, "kworker/0:1", "S", 8, 0, 5000))
	writeProcess(t, dir, 900, processStatLine(900, "late", "R", 50, 0, 95000), workerStatus, "born-inside-the-window\x00")
}

func testMonitor(t *testing.T) (*Monitor, *fakeRunner, string) {
	t.Helper()

	runner := &fakeRunner{output: []byte(failedOutput)}
	dir := procFixture(t)
	monitor := newMonitor(runner, configSettings(4), "srv", dir)
	monitor.pause = instantPause
	monitor.diskUsage = fakeDiskUsage
	monitor.userNames = fakeUserNames
	return monitor, runner, dir
}

func configSettings(threshold float64) config.LoadConfig {
	return config.LoadConfig{CheckInterval: time.Minute, Threshold: threshold}
}

func instantPause(context.Context) error {
	return nil
}

func openFixtureProc(t *testing.T, dir string) *procfs {
	t.Helper()

	proc, err := openProc(dir)
	if err != nil {
		t.Fatalf("open proc filesystem: %v", err)
	}
	t.Cleanup(func() {
		if err := proc.close(); err != nil {
			t.Errorf("close proc filesystem: %v", err)
		}
	})
	return proc
}

type fakeDirectory struct {
	readErr  error
	closeErr error
	entries  []fs.DirEntry
	pos      int
}

func (d *fakeDirectory) ReadDir(n int) ([]fs.DirEntry, error) {
	if d.readErr != nil {
		return nil, d.readErr
	}
	if d.pos >= len(d.entries) {
		return nil, io.EOF
	}
	end := len(d.entries)
	if n > 0 && d.pos+n < end {
		end = d.pos + n
	}
	batch := d.entries[d.pos:end]
	d.pos = end
	return batch, nil
}

func (d *fakeDirectory) Close() error {
	return d.closeErr
}

func (d *fakeDirectory) Stat() (fs.FileInfo, error) {
	return nil, fs.ErrInvalid
}

func (d *fakeDirectory) Read([]byte) (int, error) {
	return 0, fs.ErrInvalid
}

type fakeEntry struct {
	name string
	dir  bool
}

func (e fakeEntry) Name() string {
	return e.name
}

func (e fakeEntry) IsDir() bool {
	return e.dir
}

func (e fakeEntry) Type() fs.FileMode {
	return 0
}

func (e fakeEntry) Info() (fs.FileInfo, error) {
	return nil, fs.ErrInvalid
}

type rootDirectoryStub struct {
	dir     fs.ReadDirFile
	openErr error
}

var currentRootDirectory rootDirectoryStub

func openRootDirectoryDouble(*os.Root) (fs.ReadDirFile, error) {
	return currentRootDirectory.dir, currentRootDirectory.openErr
}

func useRootDirectoryStub(t *testing.T, stub rootDirectoryStub) {
	t.Helper()

	previous, previousStub := openRootDirectory, currentRootDirectory
	t.Cleanup(func() {
		openRootDirectory = previous
		currentRootDirectory = previousStub
	})
	openRootDirectory = openRootDirectoryDouble
	currentRootDirectory = stub
}

type statfsStub struct {
	err    error
	byPath map[string]statfsStub
	counts statfsCounts
}

var currentStatfs statfsStub

func readStatfsStub(path string) (statfsCounts, error) {
	if entry, ok := currentStatfs.byPath[path]; ok {
		return entry.counts, entry.err
	}
	return currentStatfs.counts, currentStatfs.err
}

func useStatfsStub(t *testing.T, stub statfsStub) {
	t.Helper()

	previous, previousStub := readPathStatfs, currentStatfs
	t.Cleanup(func() {
		readPathStatfs = previous
		currentStatfs = previousStub
	})
	readPathStatfs = readStatfsStub
	currentStatfs = stub
}

func sampleCounters() (before, after *counters) {
	before = &counters{
		cpu:   cpuTimes{total: 980, idle: 820},
		disk:  diskCounters{sectorsRead: 39000, sectorsWritten: 23000},
		net:   netCounters{rxBytes: 2001000, txBytes: 1001000},
		procs: procCounts{running: 3, blocked: 1},
	}
	after = &counters{
		cpu:   cpuTimes{total: 1280, idle: 960},
		disk:  diskCounters{sectorsRead: 40024, sectorsWritten: 23512},
		net:   netCounters{rxBytes: 2251000, txBytes: 1513500},
		procs: procCounts{running: 4, blocked: 2},
	}
	return before, after
}

func fakeDiskUsage(path string) (diskUsage, error) {
	return diskUsage{path: path, freeGB: 12.5, totalGB: 25.0, known: true, usedPct: 42}, nil
}

func blockedStatePath(t *testing.T) string {
	t.Helper()

	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("occupied"), 0o600); err != nil {
		t.Fatalf("create the blocking file: %v", err)
	}
	return filepath.Join(blocker, "state.json")
}

func fakeUserNames(uid int) string {
	switch uid {
	case 0:
		return "root"
	case workerUID:
		return "www-data"
	default:
		return strconv.Itoa(uid)
	}
}

func fixed(value float64, precision int) string {
	return strconv.FormatFloat(value, 'f', precision, 64)
}

type fakeRunner struct {
	output []byte
	err    error
	specs  []*cmdexec.Spec
}

func (r *fakeRunner) Run(_ context.Context, spec *cmdexec.Spec) error {
	r.specs = append(r.specs, spec)
	return r.err
}

func (r *fakeRunner) Output(_ context.Context, spec *cmdexec.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	return r.output, r.err
}

type recordedNotifier struct {
	err   error
	msgs  []notify.Message
	calls int
}

func (r *recordedNotifier) Send(_ context.Context, msg notify.Message) error {
	r.calls++
	if r.err != nil {
		return r.err
	}
	r.msgs = append(r.msgs, msg)
	return nil
}

func diskTitle(space, inodes bool, server string) string {
	title := "💾 Low Disk "
	switch {
	case space && inodes:
		title += "Space & Inodes"
	case space:
		title += "Space"
	default:
		title += "Inodes"
	}
	return title + ": " + server
}

func useRecordedLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	logs := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})
	return logs
}
