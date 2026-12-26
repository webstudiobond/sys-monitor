package load

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

func TestParseFailedUnits(t *testing.T) {
	t.Parallel()

	units := parseFailedUnits([]byte(failedOutput))
	if want := []string{"alpha.service", "beta.socket"}; !slices.Equal(units, want) {
		t.Fatalf("expected %v, got %v", want, units)
	}
	if got := parseFailedUnits([]byte("\n malformed line without unit\n●\n   ●   \n")); len(got) != 0 {
		t.Fatalf("expected failed unit names only, got %v", got)
	}
	if got := parseFailedUnits([]byte("  ● gamma.service loaded failed failed Gamma API\n")); !slices.Equal(got, []string{"gamma.service"}) {
		t.Fatalf("expected unit with leading spaces before bullet, got %v", got)
	}
	if got := parseFailedUnits(nil); len(got) != 0 {
		t.Fatalf("expected no units for an empty listing, got %v", got)
	}
}

func TestFailedUnitsQueriesSystemctl(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{output: []byte(failedOutput)}
	units, err := failedUnits(t.Context(), runner)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"alpha.service", "beta.socket"}; !slices.Equal(units, want) {
		t.Fatalf("expected %v, got %v", want, units)
	}

	if len(runner.specs) != 1 {
		t.Fatalf("expected a single systemctl call, got %d", len(runner.specs))
	}
	spec := runner.specs[0]
	wantArgs := "list-units --state=failed --no-legend --plain --no-pager --full"
	if spec.Name != cmdexec.BinSystemctl || strings.Join(spec.Args, " ") != wantArgs {
		t.Fatalf("unexpected systemctl invocation: %s %s", spec.Name, strings.Join(spec.Args, " "))
	}
}

func TestFailedUnitsPropagatesRunnerFailure(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{err: errors.New("unit registry is unreachable")}
	_, err := failedUnits(t.Context(), runner)
	if !errors.Is(err, runner.err) || !strings.Contains(err.Error(), "list failed units") {
		t.Fatalf("expected the runner failure to surface, got %v", err)
	}
}
