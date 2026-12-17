package load

import (
	"strings"
	"testing"
)

func TestParseLoadAverage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		wantErr string
		want    loadAverage
	}{
		{name: "canonical", raw: loadavgFixture, want: loadAverage{one: 4.25, five: 3.1, fifteen: 1.8}},
		{name: "without scheduling fields", raw: "0.00 0.00 0.00", want: loadAverage{}},
		{name: "too few averages", raw: "4.25 3.10\n", wantErr: "want three averages"},
		{name: "blank", raw: "", wantErr: "want three averages"},
		{name: "text instead of a number", raw: "high 3.10 1.80\n", wantErr: `malformed loadavg "high"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseLoadAverage([]byte(tc.raw))
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestLoadAverageExceeds(t *testing.T) {
	t.Parallel()

	avg := loadAverage{one: 4.25}
	if avg.exceeds(4.25) || !avg.exceeds(4) {
		t.Fatal("expected the one minute average to exceed the threshold strictly")
	}
}

func TestParsePressureFile(t *testing.T) {
	t.Parallel()

	some, full := parsePressureFile([]byte(pressureIO))
	if some == nil || *some != (psiSample{avg10: 30, avg60: 8}) || full == nil || *full != (psiSample{avg10: 12, avg60: 3}) {
		t.Fatalf("unexpected io pressure: %+v %+v", some, full)
	}
	if cpu, full := parsePressureFile([]byte(pressureCPU)); cpu == nil || *cpu != (psiSample{avg10: 25, avg60: 6}) || full != nil {
		t.Fatalf("unexpected cpu pressure without a full line: %+v %+v", cpu, full)
	}
	if some, full := parsePressureFile([]byte("some avg10=1.00 avg300=0.00 total=0\nfull broken\n\n")); some != nil || full != nil {
		t.Fatalf("expected incomplete samples to be dropped, got %+v %+v", some, full)
	}
}

func TestParsePSISampleDropsUnparseableFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want   *psiSample
		name   string
		fields string
	}{
		{
			name:   "unparseable total keeps the sample",
			fields: "avg10=30.00 avg60=8.00 avg300=2.00 total=soon",
			want:   &psiSample{avg10: 30, avg60: 8},
		},
		{name: "unparseable short average drops the sample", fields: "avg10=soon avg60=8.00 avg300=2.00 total=1234"},
		{name: "unparseable long average drops the sample", fields: "avg10=25.00 avg60=soon avg300=1.00 total=5678"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := parsePSISample(tc.fields)
			switch {
			case tc.want == nil:
				if got != nil {
					t.Fatalf("expected the sample to be dropped, got %+v", got)
				}
			case got == nil || *got != *tc.want:
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestPressureConfirms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		pressure pressure
		want     bool
	}{
		{name: "unavailable", want: true},
		{name: "available without samples", pressure: pressure{available: true}},
		{name: "cpu at both limits", pressure: pressure{available: true, cpuSome: &psiSample{avg10: 20, avg60: 5}}, want: true},
		{name: "io at both limits", pressure: pressure{available: true, ioSome: &psiSample{avg10: 15, avg60: 5}}, want: true},
		{name: "memory at both limits", pressure: pressure{available: true, memSome: &psiSample{avg10: 10, avg60: 5}}, want: true},
		{name: "peak without sustained stall", pressure: pressure{available: true, cpuSome: &psiSample{avg10: 99, avg60: 4.99}}},
		{name: "sustained without peak", pressure: pressure{available: true, memSome: &psiSample{avg10: 9.99, avg60: 99}}},
		{name: "peak and stall on different resources", pressure: pressure{available: true, ioSome: &psiSample{avg10: 40}, cpuSome: &psiSample{avg60: 40}}, want: false},
		{name: "full lines are ignored", pressure: pressure{available: true, ioFull: &psiSample{avg10: 99, avg60: 99}, memFull: &psiSample{avg10: 99, avg60: 99}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.pressure.confirms(); got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestReadPressure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	proc := openFixtureProc(t, dir)

	absent := readPressure(proc)
	if absent.available {
		t.Fatal("expected a host without pressure files to report PSI as unavailable")
	}

	writeProc(t, dir, "pressure/cpu", pressureCPU)
	writeProc(t, dir, "pressure/io", pressureIO)
	current := readPressure(proc)
	if !current.available || current.cpuSome == nil || current.ioSome == nil || current.ioFull == nil {
		t.Fatalf("expected the readable pressure files to be parsed: %+v", current)
	}
	if current.memSome != nil || current.memFull != nil {
		t.Fatalf("expected memory pressure to stay absent: %+v", current)
	}

	emptyDir := t.TempDir()
	emptyProc := openFixtureProc(t, emptyDir)
	writeProc(t, emptyDir, "pressure/cpu", "")
	emptyPressure := readPressure(emptyProc)
	if emptyPressure.available || !emptyPressure.confirms() {
		t.Fatalf("expected unparseable pressure file to leave PSI unavailable and allow alerts, got %+v", emptyPressure)
	}
}
