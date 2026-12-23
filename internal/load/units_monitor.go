package load

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

const (
	unitCommandTimeout = 10 * time.Second
	unitLogLines       = "10"
	maxUnitLogBytes    = 1500
	maxUnitLineBytes   = 300
	minInvocationIDLen = 16
	maxInvocationIDLen = 64
	unitShowProperties = "LoadState,ActiveState,SubState,Result,ExecMainStatus,InvocationID,StateChangeTimestamp,NRestarts"
)

type unitStatus struct {
	unit                 string
	loadState            string
	activeState          string
	subState             string
	result               string
	execMainStatus       string
	invocationID         string
	stateChangeTimestamp string
	restarts             uint64
	hasRestarts          bool
}

// ValidateWatchedUnits verifies on Linux that every configured unit exists in systemd.
func ValidateWatchedUnits(ctx context.Context, runner cmdexec.Runner, units []string) error {
	if len(units) == 0 || !isLinux() {
		return nil
	}
	return validateWatchedUnits(ctx, runner, units)
}

func validateWatchedUnits(ctx context.Context, runner cmdexec.Runner, units []string) error {
	if runner == nil {
		return errors.New("command runner is required")
	}
	for _, unit := range units {
		props, err := showUnitProperties(ctx, runner, "LoadState", unit)
		if err != nil {
			return fmt.Errorf("inspect unit %q: %w", unit, err)
		}

		loadState := props["LoadState"]
		if loadState == "" || loadState == "not-found" || loadState == "error" {
			return fmt.Errorf("watched unit %q is not found (LoadState=%s)", unit, loadState)
		}
	}
	return nil
}

// UnitMonitor polls configured systemd units and sends deduplicated failure alerts with journal context.
type UnitMonitor struct {
	runner    cmdexec.Runner
	reported  map[string]string
	watchSet  map[string]struct{}
	restarts  *restartTracker
	server    string
	statePath string
	units     []string
	interval  time.Duration
	loaded    bool
	dirty     bool
}

// NewUnitMonitor creates a monitor that watches settings.Watch units and persists reported failures to statePath.
func NewUnitMonitor(runner cmdexec.Runner, settings config.UnitsConfig, serverName, statePath string) *UnitMonitor {
	units := slices.Clone(settings.Watch)
	watchSet := make(map[string]struct{}, len(units))
	for _, unit := range units {
		watchSet[unit] = struct{}{}
	}
	return &UnitMonitor{
		runner:    runner,
		reported:  make(map[string]string),
		watchSet:  watchSet,
		restarts:  newRestartTracker(settings.Restarts, len(units)),
		units:     units,
		server:    serverName,
		statePath: statePath,
		interval:  settings.CheckInterval,
	}
}

// Interval returns the delay between two consecutive unit health checks.
func (m *UnitMonitor) Interval() time.Duration {
	return m.interval
}

// HasWatches reports whether at least one systemd unit is configured for monitoring.
func (m *UnitMonitor) HasWatches() bool {
	return len(m.units) > 0
}

// Check inspects every watched unit, notifies once per failed invocation, and clears recovered entries.
func (m *UnitMonitor) Check(ctx context.Context, notifier notify.Notifier, now time.Time) {
	if len(m.units) == 0 || m.runner == nil {
		return
	}
	m.ensureLoaded()

	dirty := m.dirty
	for _, unit := range m.units {
		if ctx.Err() != nil {
			break
		}
		if m.checkOne(ctx, notifier, unit, now) {
			dirty = true
		}
	}

	m.persistIfDirty(dirty)
}

func (m *UnitMonitor) checkOne(ctx context.Context, notifier notify.Notifier, unit string, now time.Time) bool {
	status, err := m.inspectUnit(ctx, unit)
	if err != nil {
		slog.Warn("unit status check failed", "unit", unit, "error", err)
		return false
	}

	recent, shouldAlert := m.restarts.observe(unit, status.restarts, status.hasRestarts, now)
	if status.activeState != "failed" {
		dirty := false
		if _, had := m.reported[unit]; had {
			delete(m.reported, unit)
			dirty = true
		}
		if shouldAlert {
			m.reportRestartLoop(ctx, notifier, &status, recent, now)
		}
		return dirty
	}

	key := unitFailureKey(&status)
	if m.reported[unit] == key {
		slog.Debug("unit failure already reported", "unit", unit, "key", key)
		return false
	}

	logs := m.fetchUnitLogs(ctx, unit, status.invocationID)
	msg := unitFailedMessage(m.server, &status, logs, now)
	if err := notifier.Send(ctx, msg); err != nil {
		slog.Error("unit failure notification failed", "unit", unit, "error", err)
		return false
	}

	m.reported[unit] = key
	return true
}

func (m *UnitMonitor) ensureLoaded() {
	if m.loaded {
		return
	}
	m.loaded = true
	if m.statePath == "" {
		return
	}
	saved, err := state.Load(m.statePath)
	if err != nil {
		slog.Warn("watched unit state could not be loaded", "error", err)
		return
	}
	for unit, key := range saved.FailedUnits {
		if _, watched := m.watchSet[unit]; watched && key != "" {
			m.reported[unit] = key
		}
	}
}

func (m *UnitMonitor) persistIfDirty(dirty bool) {
	if !dirty || m.statePath == "" {
		return
	}
	snapshot := maps.Clone(m.reported)
	if len(snapshot) == 0 {
		snapshot = nil
	}
	if err := state.Update(m.statePath, func(current *state.State) {
		current.FailedUnits = snapshot
	}); err != nil {
		slog.Error("watched unit state cannot be saved", "error", err)
		m.dirty = true
		return
	}
	m.dirty = false
}

func (m *UnitMonitor) inspectUnit(ctx context.Context, unit string) (unitStatus, error) {
	props, err := showUnitProperties(ctx, m.runner, unitShowProperties, unit)
	if err != nil {
		return unitStatus{}, err
	}

	restarts, hasRestarts := parseRestartCount(props["NRestarts"])
	return unitStatus{
		unit:                 unit,
		loadState:            props["LoadState"],
		activeState:          props["ActiveState"],
		subState:             props["SubState"],
		result:               props["Result"],
		execMainStatus:       props["ExecMainStatus"],
		invocationID:         props["InvocationID"],
		stateChangeTimestamp: props["StateChangeTimestamp"],
		restarts:             restarts,
		hasRestarts:          hasRestarts,
	}, nil
}

func parseRestartCount(raw string) (uint64, bool) {
	if raw == "" {
		return 0, false
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

func showUnitProperties(ctx context.Context, runner cmdexec.Runner, properties, unit string) (map[string]string, error) {
	callCtx, cancel := context.WithTimeout(ctx, unitCommandTimeout)
	defer cancel()

	output, err := runner.Output(callCtx, &cmdexec.Spec{
		Name: cmdexec.BinSystemctl,
		Args: []string{"show", noPagerFlag, "--property=" + properties, "--", unit},
	})
	if err != nil {
		return nil, fmt.Errorf("systemctl show %s: %w", unit, err)
	}
	return parseUnitProperties(output), nil
}

func (m *UnitMonitor) fetchJournalExcerpt(ctx context.Context, filter string) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, unitCommandTimeout)
	defer cancel()

	output, err := m.runner.Output(callCtx, &cmdexec.Spec{
		Name: cmdexec.BinJournalctl,
		Args: []string{filter, "-n", unitLogLines, noPagerFlag, "--output=cat"},
	})
	if err != nil {
		return "", fmt.Errorf("journalctl %s: %w", filter, err)
	}
	return sanitizeUnitLogs(output), nil
}

func (m *UnitMonitor) fetchUnitLogs(ctx context.Context, unit, invocationID string) string {
	if !isValidInvocationID(invocationID) {
		return ""
	}
	logs, err := m.fetchJournalExcerpt(ctx, "_SYSTEMD_INVOCATION_ID="+invocationID)
	if err != nil {
		slog.Warn("unit failure logs could not be read", "unit", unit, "invocation_id", invocationID, "error", err)
		return ""
	}
	return logs
}

func parseUnitProperties(output []byte) map[string]string {
	props := make(map[string]string, 8)
	for line := range strings.SplitSeq(string(output), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		props[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return props
}

func unitFailureKey(status *unitStatus) string {
	if isValidInvocationID(status.invocationID) {
		return status.invocationID
	}
	if status.stateChangeTimestamp != "" {
		return "ts:" + status.stateChangeTimestamp
	}
	return "failed"
}

func isValidInvocationID(id string) bool {
	if len(id) < minInvocationIDLen || len(id) > maxInvocationIDLen {
		return false
	}
	hasNonZero := false
	for i := range len(id) {
		b := id[i]
		isDigit := b >= '0' && b <= '9'
		isLowerHex := b >= 'a' && b <= 'f'
		isUpperHex := b >= 'A' && b <= 'F'
		if !isDigit && !isLowerHex && !isUpperHex {
			return false
		}
		if b != '0' {
			hasNonZero = true
		}
	}
	return hasNonZero
}

func sanitizeUnitLogs(output []byte) string {
	lineLimit := min(maxUnitLineBytes, maxUnitLogBytes)
	var body strings.Builder
	for rawLine := range strings.SplitSeq(string(output), "\n") {
		trimmed := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		clean := printable.Clip(trimmed, lineLimit)
		if body.Len() > 0 {
			if body.Len()+1+len(clean) > maxUnitLogBytes {
				break
			}
			body.WriteByte('\n')
		}
		body.WriteString(clean)
	}
	return body.String()
}

func formatUnitState(status *unitStatus) string {
	stateText := printable.Text(status.activeState)
	if status.subState != "" {
		stateText += " (" + printable.Text(status.subState) + ")"
	}
	return stateText
}

func formatUnitResult(status *unitStatus, fallback string) string {
	resultText := printable.Text(status.result)
	if resultText == "" {
		resultText = fallback
	}
	if status.execMainStatus != "" && status.execMainStatus != "0" {
		resultText += ", exit code " + printable.Text(status.execMainStatus)
	}
	return resultText
}

func appendUnitLogs(body *strings.Builder, logs string) {
	if logs == "" {
		return
	}
	body.WriteString("\n\nRecent Logs:\n")
	body.WriteString(logs)
}

func unitFailedMessage(server string, status *unitStatus, logs string, now time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nUnit: %s\nState: %s\nResult: %s",
		now.Format(time.DateTime), printable.Text(status.unit), formatUnitState(status), formatUnitResult(status, "unknown"))
	if status.stateChangeTimestamp != "" {
		fmt.Fprintf(&body, "\nFailed At: %s", printable.Text(status.stateChangeTimestamp))
	}
	appendUnitLogs(&body, logs)

	return notify.Message{
		Category: notify.CategoryUnits,
		Title:    "🚨 Unit Failed: " + server,
		Body:     body.String(),
	}
}
