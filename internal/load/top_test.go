package load

import (
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestParseProcessStat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		raw   string
		want  processStat
		valid bool
	}{
		{
			name:  "command with brackets and spaces",
			raw:   "421 (a)b) (c) S 0 1 1 0 -1 4194560 10 0 1 0 100 200 0 0 20 0 4 0 90000 100000\n",
			want:  processStat{startTime: 90000, systemTime: 200, userTime: 100},
			valid: true,
		},
		{
			name:  "with resident pages field",
			raw:   "421 (worker) S 0 1 1 0 -1 4194560 10 0 1 0 100 200 0 0 20 0 4 0 90000 100000 4096\n",
			want:  processStat{startTime: 90000, systemTime: 200, userTime: 100, rssPages: 4096},
			valid: true,
		},
		{name: "missing brackets", raw: "421 nginx S 0 1\n"},
		{name: "truncated", raw: "421 (nginx) S 0 1 1 0 -1 0 0 0 0 0 100 200\n"},
		{name: "non numeric times", raw: "421 (nginx) S 0 1 1 0 -1 4194560 10 0 1 0 many 200 0 0 20 0 4 0 90000 100000\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := parseProcessStat([]byte(tc.raw))
			if ok != tc.valid || got != tc.want {
				t.Fatalf("expected %+v, %v, got %+v, %v", tc.want, tc.valid, got, ok)
			}
		})
	}
}

func TestParseProcessStatus(t *testing.T) {
	t.Parallel()

	want := processDetail{name: "php-fpm", residentKB: 200000, uid: workerUID}
	if got := parseProcessStatus([]byte(workerStatus)); got != want {
		t.Fatalf("expected %+v, got %+v", want, got)
	}

	want = processDetail{name: "kthreadd", uid: 0}
	if got := parseProcessStatus([]byte("Name:\tkthreadd\nState:\tS (sleeping)\nUid:\t0\t0\t0\t0\n")); got != want {
		t.Fatalf("expected %+v, got %+v", want, got)
	}

	if got := parseProcessStatus([]byte("VmRSS: many\nUid: 0\nName\n")); got != (processDetail{uid: -1}) {
		t.Fatalf("expected malformed fields to be ignored, got %+v", got)
	}
	if got := parseProcessStatus([]byte("Name:\torphan\nState:\tS (sleeping)\nVmRSS:\t   100 kB\n")); got != (processDetail{name: "orphan", residentKB: 100, uid: -1}) {
		t.Fatalf("expected missing Uid line to default to -1, got %+v", got)
	}
}

func TestParseUID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want int
	}{
		{name: "effective uid", raw: "1000\t33\t33\t0", want: workerUID},
		{name: "privileged uid", raw: "\t0\t0\t0\t0", want: 0},
		{name: "single field", raw: "1000", want: -1},
		{name: "letters instead of digits", raw: "1000 www", want: -1},
		{name: "missing uid line", raw: "", want: -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := parseUID(tc.raw); got != tc.want {
				t.Fatalf("expected %d, got %d", tc.want, got)
			}
		})
	}
}

func TestParseCgroupUnit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "systemd service", raw: "0::/system.slice/php8.3-fpm.service\n", want: "php8.3-fpm.service"},
		{name: "delegated cgroup v2 subtree", raw: "0::/system.slice/pool.service/subpool/child\n", want: "pool.service"},
		{name: "nested service picks innermost", raw: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/foo.service/worker\n", want: "foo.service"},
		{name: "bare service suffix ignored", raw: "0::/system.slice/.service\n", want: ""},
		{name: "docker wins under delegated service", raw: "0::/system.slice/docker.service/docker-11112222333344445555666677778888.scope\n", want: "docker:111122223333"},
		{name: "templated service", raw: "0::/system.slice/system-postgresql.slice/postgresql@16-main.service\n", want: "postgresql@16-main.service"},
		{name: "docker scope", raw: "0::/system.slice/docker-0123456789abcdef0123456789abcdef.scope\n", want: "docker:0123456789ab"},
		{name: "docker cgroup v1 path", raw: "12:memory:/docker/fedcba9876543210fedcba9876543210\n", want: "docker:fedcba987654"},
		{name: "docker wins over service on mixed hierarchy", raw: "1:name=systemd:/system.slice/containerd.service\n2:cpu:/docker/abcdef0123456789abcdef\n", want: "docker:abcdef012345"},
		{name: "non hex docker path ignored", raw: "0::/system.slice/docker-nothexstring12.scope\n", want: ""},
		{name: "init scope ignored", raw: "0::/init.scope\n", want: ""},
		{name: "user session scope ignored", raw: "0::/user.slice/user-1000.slice/session-1.scope\n", want: ""},
		{name: "malformed lines", raw: "invalid\n0:missingcolon\n", want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := parseCgroupUnit([]byte(tc.raw)); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestFormatProcessLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		proc string
		unit string
		want string
	}{
		{name: "name without unit", proc: "cron", want: "cron"},
		{name: "matching service name deduplicated", proc: "angie", unit: "angie.service", want: "angie.service"},
		{name: "distinct service shown", proc: "uvicorn", unit: "app-worker.service", want: "uvicorn [app-worker.service]"},
		{name: "docker container shown", proc: "node", unit: "docker:0123456789ab", want: "node [docker:0123456789ab]"},
		{name: "empty name with unit", unit: "worker.service", want: "worker.service"},
		{name: "both empty", want: "unknown"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := formatProcessLabel(tc.proc, tc.unit); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestHumanKilobytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want      string
		kilobytes uint64
	}{
		{kilobytes: 0, want: "0K"},
		{kilobytes: 1023, want: "1023K"},
		{kilobytes: 1024, want: "1M"},
		{kilobytes: 15000, want: "15M"},
		{kilobytes: kilobytesPerGB, want: "1.0G"},
		{kilobytes: 4000000, want: "3.8G"},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			if got := humanKilobytes(tc.kilobytes); got != tc.want {
				t.Fatalf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestReadProcessTimes(t *testing.T) {
	t.Parallel()

	proc := openFixtureProc(t, procFixture(t))

	stats := readProcessTimes(proc)
	want := processStat{startTime: 90000, systemTime: 100, userTime: 100}
	if len(stats) != 5 || stats[421] != want {
		t.Fatalf("expected five processes with %+v among them, got %+v", want, stats)
	}
}

func TestReadProcessTimesSkipsProcessesWithoutStat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProcess(t, dir, 421, processStatLine(421, "php-fpm: pool www", "S", 100, 100, 90000), workerStatus, "")
	writeProc(t, dir, "512/status", workerStatus)

	stats := readProcessTimes(openFixtureProc(t, dir))
	if len(stats) != 1 || stats[421].startTime != 90000 {
		t.Fatalf("expected only processes with a readable stat file, got %+v", stats)
	}
}

func TestReadProcessTimesLogsTruncationWarning(t *testing.T) {
	total := maxSampledPIDs + 2
	entries := make([]fs.DirEntry, 0, total)
	for index := range total {
		entries = append(entries, fakeEntry{name: strconv.Itoa(index + 1), dir: true})
	}
	useRootDirectoryStub(t, rootDirectoryStub{dir: &fakeDirectory{entries: entries}})
	logs := useRecordedLog(t)
	proc := openFixtureProc(t, t.TempDir())

	readProcessTimes(proc)

	if !strings.Contains(logs.String(), "process listing truncated at sampling limit") {
		t.Fatalf("expected truncation warning in logs, got %q", logs.String())
	}
}

func TestReadProcessTimesSurvivesUnlistableRoot(t *testing.T) {
	useRootDirectoryStub(t, rootDirectoryStub{openErr: errors.New("the root is not a directory")})
	proc := openFixtureProc(t, procFixture(t))

	if got := readProcessTimes(proc); got != nil {
		t.Fatalf("expected no processes for an unlistable root, got %+v", got)
	}
}

func TestReadProcessDetail(t *testing.T) {
	t.Parallel()

	proc := openFixtureProc(t, procFixture(t))

	want := processDetail{name: "php-fpm", unit: "php8.3-fpm.service", residentKB: 200000, uid: workerUID}
	if got, ok := readProcessDetail(proc, 421, 90000); !ok || got != want {
		t.Fatalf("expected %+v, got %+v, %v", want, got, ok)
	}
	if got, ok := readProcessDetail(proc, 777, 5000); !ok || got.name != "kworker/0:1" || got.unit != "" {
		t.Fatalf("expected kernel thread status without unit, got %+v, %v", got, ok)
	}
	if _, ok := readProcessDetail(proc, 421, 99999); ok {
		t.Fatal("expected a recycled process with mismatched startTime to be rejected")
	}
	if _, ok := readProcessDetail(proc, 404, 1); ok {
		t.Fatal("expected a vanished process to be reported as missing")
	}
}

func TestBuildSelfProcess(t *testing.T) {
	t.Parallel()

	proc := openFixtureProc(t, procFixture(t))

	self := buildSelfProcess(proc, 421, 90000, 15, 300, 4, 16777216)
	if self == nil || self.pid != 421 || self.residentKB != 200000 || fixed(self.cpuPct, 1) != "20.0" || fixed(self.memPct, 1) != "1.2" {
		t.Fatalf("unexpected self diagnostics %+v", self)
	}
	if self := buildSelfProcess(proc, 421, 99999, 15, 300, 4, 16777216); self != nil {
		t.Fatalf("expected no diagnostics for a recycled self pid, got %+v", self)
	}
	if self := buildSelfProcess(proc, 404, 1, 15, 300, 4, 16777216); self != nil {
		t.Fatalf("expected no diagnostics for a process without status, got %+v", self)
	}
}

func TestResolveUserNameEscapesControlCharacters(t *testing.T) {
	t.Parallel()

	cache := make(map[int]string)
	calls := 0
	lookup := func(int) string {
		calls++
		return "\x1b[31mroot\u202e"
	}

	got := resolveUserName(42, cache, lookup)
	want := `\x1b[31mroot\u202e`
	if got != want || resolveUserName(42, cache, lookup) != want || calls != 1 {
		t.Fatalf("expected escaped cached username %q with 1 lookup, got %q (%d calls)", want, got, calls)
	}
}

func TestIsContainerHex(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "lowercase hexadecimal", value: "0123456789ab", want: true},
		{name: "uppercase hexadecimal", value: "0123456789AB", want: true},
		{name: "shorter than a short image identifier", value: "0123456789a"},
		{name: "no characters", value: ""},
		{name: "letter outside the hexadecimal range", value: "0123456789ag"},
		{name: "separator inside the identifier", value: "01234567-89ab"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := isContainerHex(tc.value); got != tc.want {
				t.Fatalf("isContainerHex(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestReadProcessesRanksStableProcesses(t *testing.T) {
	t.Parallel()

	monitor, _, dir := testMonitor(t)
	proc := openFixtureProc(t, dir)

	before, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read the first sample: %v", err)
	}
	writeSecondSample(t, dir)
	after, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read the second sample: %v", err)
	}

	processes, self := monitor.readProcesses(proc, before, after, 16777216)
	if self != nil || len(processes) != 3 {
		t.Fatalf("expected only the 3 surviving processes without self, got processes=%+v self=%+v", processes, self)
	}
	for _, pid := range []int{900, 512, 640} {
		if slices.ContainsFunc(processes, func(current *process) bool { return current.pid == pid }) {
			t.Fatalf("expected process %d to be skipped, got %+v", pid, processes)
		}
	}
	if got := renderProcesses(processes); got != topSummary || strings.Contains(got, "top-secret-password") {
		t.Fatalf("unexpected process summary:\n%s", got)
	}
}

func TestReadProcessesKeepsBusiestFive(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProc(t, dir, "stat", statFirst)
	for pid := range 12 {
		writeProcess(t, dir, pid+100, processStatLine(pid+100, "idle", "S", 10, 0, uint64(pid+1)), kernelStatus, "")
	}
	proc := openFixtureProc(t, dir)
	monitor := newMonitor(nil, configSettings(1), "srv", dir)

	sample, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read the sample: %v", err)
	}
	processes, _ := monitor.readProcesses(proc, sample, sample, 16777216)
	if len(processes) != topProcessLimit {
		t.Fatalf("expected %d processes, got %d", topProcessLimit, len(processes))
	}
	for index, current := range processes {
		if want := strconv.Itoa(index + 100); strconv.Itoa(current.pid) != want {
			t.Fatalf("expected pid %s at position %d, got %+v", want, index, processes)
		}
	}
}

func TestSystemUserNameFallsBackToUID(t *testing.T) {
	t.Parallel()

	if got := systemUserName(-1); got != "?" {
		t.Fatalf("expected negative UID to render as ?, got %q", got)
	}
	if got := systemUserName(99999999); got != "99999999" {
		t.Fatalf("expected the numeric fallback, got %q", got)
	}
}

func TestReadProcessesBoundsDetailLookupsAndCachesUsers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProc(t, dir, "stat", statFirst)
	statWithRSS := func(pid int, ticks, rss uint64) string {
		return strconv.Itoa(pid) + " (proc" + strconv.Itoa(pid) + ") S 0 1 1 0 -1 4194560 10 0 1 0 " +
			strconv.FormatUint(ticks, 10) + " 0 0 0 20 0 4 0 100 100000 " + strconv.FormatUint(rss, 10) + "\n"
	}

	writeProc(t, dir, "200/stat", statWithRSS(200, 900, 50))
	writeProcess(t, dir, 201, statWithRSS(201, 800, 50), "Name:\talpha\nUid:\t33\t33\t33\t0\nVmRSS:\t   1000 kB\n", "")
	writeProcess(t, dir, 202, statWithRSS(202, 700, 50), "Name:\tbeta\nUid:\t33\t33\t33\t0\nVmRSS:\t   1000 kB\n", "")
	writeProcess(t, dir, 203, statWithRSS(203, 600, 50), "Name:\tgamma\nVmRSS:\t   1000 kB\n", "")
	writeProcess(t, dir, 204, statWithRSS(204, 500, 50), "Name:\tdelta\nUid:\t0\t0\t0\t0\nVmRSS:\t   1000 kB\n", "")
	writeProcess(t, dir, 205, statWithRSS(205, 400, 50), "Name:\tepsilon\nUid:\t0\t0\t0\t0\nVmRSS:\t   1000 kB\n", "")

	for idx := range 6 {
		pid := 300 + idx
		writeProc(t, dir, strconv.Itoa(pid)+"/stat", statWithRSS(pid, 100, uint64(idx+1)))
	}

	proc := openFixtureProc(t, dir)
	sample, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}

	var lookups []int
	monitor := newMonitor(nil, configSettings(1), "srv", dir)
	monitor.userNames = func(uid int) string {
		lookups = append(lookups, uid)
		return fakeUserNames(uid)
	}

	processes, _ := monitor.readProcesses(proc, sample, sample, 16777216)
	if len(processes) != topProcessLimit {
		t.Fatalf("expected %d live processes despite vanished candidate 200, got %+v", topProcessLimit, processes)
	}
	wantPIDs := []int{201, 202, 203, 204, 205}
	for i, wantPID := range wantPIDs {
		if processes[i].pid != wantPID {
			t.Fatalf("expected pid %d at index %d, got %+v", wantPID, i, processes)
		}
	}
	if processes[2].user != "?" {
		t.Fatalf("expected missing Uid line on pid 203 to resolve to ?, got %q", processes[2].user)
	}
	if !slices.Equal(lookups, []int{33, 0}) {
		t.Fatalf("expected cached user lookups only for top-5 unique non-negative UIDs [33 0], got %v", lookups)
	}
}

func TestReadProcessesScalesCPUByCoreCount(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	firstStat := strings.Join([]string{
		"cpu  100 0 0 300 0 0 0 0 0 0",
		"cpu0 25 0 0 75 0 0 0 0 0 0",
		"cpu1 25 0 0 75 0 0 0 0 0 0",
		"cpu2 25 0 0 75 0 0 0 0 0 0",
		"cpu3 25 0 0 75 0 0 0 0 0 0",
	}, "\n") + "\n"
	secondStat := strings.Join([]string{
		"cpu  450 0 0 350 0 0 0 0 0 0",
		"cpu0 125 0 0 75 0 0 0 0 0 0",
		"cpu1 100 0 0 100 0 0 0 0 0 0",
		"cpu2 125 0 0 75 0 0 0 0 0 0",
		"cpu3 100 0 0 100 0 0 0 0 0 0",
	}, "\n") + "\n"

	writeProc(t, dir, "stat", firstStat)
	writeProcess(t, dir, 101, processStatLine(101, "single-core", "R", 0, 0, 100), workerStatus, "")
	writeProcess(t, dir, 102, processStatLine(102, "multi-core", "R", 0, 0, 100), initStatus, "")

	proc := openFixtureProc(t, dir)
	before, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read first sample: %v", err)
	}

	writeProc(t, dir, "stat", secondStat)
	writeProc(t, dir, "101/stat", processStatLine(101, "single-core", "R", 100, 0, 100))
	writeProc(t, dir, "102/stat", processStatLine(102, "multi-core", "R", 250, 0, 100))

	after, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read second sample: %v", err)
	}

	monitor := newMonitor(nil, configSettings(1), "srv", dir)
	monitor.userNames = fakeUserNames
	processes, _ := monitor.readProcesses(proc, before, after, 16777216)
	if len(processes) != 2 {
		t.Fatalf("expected 2 processes, got %+v", processes)
	}
	if processes[0].pid != 102 || fixed(processes[0].cpuPct, 1) != "250.0" {
		t.Fatalf("expected pid 102 at 250.0%% CPU, got %+v", processes[0])
	}
	if processes[1].pid != 101 || processes[1].cpuPct < 99.9 || processes[1].cpuPct > 100.1 {
		t.Fatalf("expected pid 101 at ~100.0%% CPU, got %+v", processes[1])
	}
}

func TestReadProcessesExcludesSelfFromTopAndReturnsSelfDiagnostics(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeProc(t, dir, "stat", statFirst)
	writeProcess(t, dir, 999, processStatLine(999, "sys-monitor", "R", 0, 0, 10), workerStatus, "")
	for idx := range 6 {
		pid := 200 + idx
		writeProcess(t, dir, pid, processStatLine(pid, "worker", "S", 0, 0, 10), initStatus, "")
	}

	proc := openFixtureProc(t, dir)
	before, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read first sample: %v", err)
	}

	writeProc(t, dir, "stat", statSecond)
	writeProc(t, dir, "999/stat", processStatLine(999, "sys-monitor", "R", 15, 0, 10))
	for idx := range 6 {
		pid := 200 + idx
		writeProc(t, dir, strconv.Itoa(pid)+"/stat", processStatLine(pid, "worker", "S", uint64((idx+1)*10), 0, 10))
	}

	after, err := readCounters(proc)
	if err != nil {
		t.Fatalf("read second sample: %v", err)
	}

	var lookupPIDs []int
	monitor := newMonitor(nil, configSettings(1), "srv", dir)
	monitor.selfPID = 999
	monitor.userNames = func(uid int) string {
		lookupPIDs = append(lookupPIDs, uid)
		return fakeUserNames(uid)
	}

	processes, self := monitor.readProcesses(proc, before, after, 16777216)
	if len(processes) != topProcessLimit {
		t.Fatalf("expected %d top processes excluding self, got %+v", topProcessLimit, processes)
	}
	for _, current := range processes {
		if current.pid == 999 {
			t.Fatalf("expected self pid 999 to be excluded from Top Processes, got %+v", processes)
		}
	}
	if self == nil || self.pid != 999 || self.residentKB != 200000 || fixed(self.cpuPct, 1) != "5.0" {
		t.Fatalf("unexpected self diagnostics %+v", self)
	}
	if !slices.Equal(lookupPIDs, []int{0}) {
		t.Fatalf("expected user lookup only for workers (uid 0), not self (uid 33), got %v", lookupPIDs)
	}
}
