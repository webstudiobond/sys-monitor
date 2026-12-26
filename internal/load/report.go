package load

import (
	"fmt"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

type snapshot struct {
	self      *process
	pressure  pressure
	at        time.Time
	processes []*process
	failed    []string
	disks     []diskUsage
	activity  activity
	load      loadAverage
	memory    memoryStats
}

func renderReport(server string, current *snapshot) *notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\n", current.at.Format(time.DateTime))
	fmt.Fprintf(&body, "Load Avg: %.2f, %.2f, %.2f\n", current.load.one, current.load.five, current.load.fifteen)
	fmt.Fprintf(&body, "Procs: %d running, %d blocked\n", current.activity.procs.running, current.activity.procs.blocked)
	fmt.Fprintf(&body, "CPU: %.1f%%\n", current.activity.cpuPct)
	fmt.Fprintf(&body, "Memory: %.2f GB / %.2f GB (%.1f%%)\n", current.memory.usedGB, current.memory.totalGB, current.memory.usedPct)
	fmt.Fprintf(&body, "Swap: %.2f GB / %.2f GB (%.1f%%)\n", current.memory.swapUsedGB, current.memory.swapTotalGB, current.memory.swapPct)
	fmt.Fprintf(&body, "Disk I/O: Read %.2f MB/s, Write %.2f MB/s\n", current.activity.diskReadMBps, current.activity.diskWriteMBps)
	fmt.Fprintf(&body, "Network: In %.2f Mbps, Out %.2f Mbps\n", current.activity.netRxMbps, current.activity.netTxMbps)
	body.WriteString(renderDiskUsages(current.disks))
	if len(current.failed) > 0 {
		fmt.Fprintf(&body, "\nFailed Services: %s", renderFailedUnits(current.failed))
	}
	body.WriteString("\n\n")
	body.WriteString(renderPressure(current.pressure))
	if top := renderProcesses(current.processes); top != "" {
		body.WriteString("\n\n")
		body.WriteString(top)
	}
	if self := renderSelfDiagnostics(current.self); self != "" {
		body.WriteString("\n\n")
		body.WriteString(self)
	}

	return &notify.Message{
		Category: notify.CategoryLoad,
		Title:    "💥 High Load: " + server,
		Body:     body.String(),
	}
}

func renderFailedUnits(units []string) string {
	escaped := make([]string, 0, len(units))
	for _, unit := range units {
		escaped = append(escaped, printable.Text(unit))
	}
	return strings.Join(escaped, ", ")
}

func renderDiskUsages(disks []diskUsage) string {
	if len(disks) == 0 {
		return "FS /: unknown"
	}
	lines := make([]string, 0, len(disks))
	for _, usage := range disks {
		lines = append(lines, renderDiskUsage(usage))
	}
	return strings.Join(lines, "\n")
}

func renderDiskUsage(usage diskUsage) string {
	label := usage.path
	if label == "" {
		label = "/"
	} else {
		label = printable.Text(label)
	}
	if !usage.known {
		return "FS " + label + ": unknown"
	}
	if usage.inodesKnown {
		return fmt.Sprintf("FS %s: %.2f GB free (%d%% used, %d%% inodes)", label, usage.freeGB, usage.usedPct, usage.inodesUsedPct)
	}
	return fmt.Sprintf("FS %s: %.2f GB free (%d%% used)", label, usage.freeGB, usage.usedPct)
}

func renderPressure(current pressure) string {
	if !current.available {
		return "(PSI unavailable)"
	}
	lines := []string{"PSI (10s / 60s avg):"}
	for _, level := range []struct {
		sample *psiSample
		label  string
	}{{current.cpuSome, "CPU some"}, {current.ioSome, "IO some"}, {current.ioFull, "IO full"}, {current.memSome, "Mem some"}, {current.memFull, "Mem full"}} {
		lines = append(lines, fmt.Sprintf("%s: %s", level.label, renderPSISample(level.sample)))
	}
	return strings.Join(lines, "\n")
}

func renderPSISample(sample *psiSample) string {
	if sample == nil {
		return "n/a / n/a"
	}
	return fmt.Sprintf("%.2f%% / %.2f%%", sample.avg10, sample.avg60)
}
