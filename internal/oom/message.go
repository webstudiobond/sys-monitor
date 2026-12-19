package oom

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const kilobytesPerUnit = 1024

var memoryUnits = []string{"KB", "MB", "GB", "TB", "PB"}

func killMessage(server string, victim *kill, alertAt time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nKilled At: %s\n", alertAt.Format(time.DateTime), victim.at.Format(time.DateTime))
	fmt.Fprintf(&body, "Victim: %s (%s)\n", victim.name, victim.identity())
	if victim.hasMemory {
		fmt.Fprintf(&body, "Memory: %s\n", victim.memory())
	}
	if victim.memcg {
		body.WriteString("Scope: memory cgroup")
		if victim.oomMemcg != "" {
			fmt.Fprintf(&body, " %s", victim.oomMemcg)
		}
		body.WriteString("\n")
	}
	if victim.taskMemcg != "" && (victim.taskMemcg != victim.oomMemcg || !victim.memcg) {
		fmt.Fprintf(&body, "Task cgroup: %s\n", victim.taskMemcg)
	}
	if victim.trigger != "" {
		fmt.Fprintf(&body, "Trigger: %s invoked oom-killer\n", victim.trigger)
	}

	return notify.Message{
		Category: notify.CategoryOOM,
		ID:       rand.Text(),
		Title:    "💀 OOM Kill: " + server,
		Body:     strings.TrimRight(body.String(), "\n"),
	}
}

func digestMessage(server string, pending *batch, alertAt time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\n", alertAt.Format(time.DateTime))
	if pending.downtime > 0 {
		fmt.Fprintf(&body, "Downtime: %s\n", pending.downtime.Round(time.Second))
	}
	fmt.Fprintf(&body, "Period: %s - %s\nOOM kills: %d\n",
		pending.firstAt.Format(time.DateTime), pending.lastAt.Format(time.DateTime), pending.total)
	if pending.total > len(pending.latest) {
		fmt.Fprintf(&body, "Showing the latest %d.\n", len(pending.latest))
	}
	body.WriteString("\n")
	for _, item := range pending.latest {
		fmt.Fprintf(&body, "%s %s (pid %d)", item.at.Format(time.TimeOnly), item.name, item.pid)
		if path := item.location(); path != "" {
			fmt.Fprintf(&body, " %s", printable.Clip(path, digestPathSize))
		}
		body.WriteString("\n")
	}

	return notify.Message{
		Category: notify.CategoryOOM,
		ID:       pending.id + "_" + strconv.Itoa(pending.total),
		Title:    "💀 OOM Kills: " + server,
		Body:     strings.TrimRight(body.String(), "\n"),
	}
}

func (k *kill) identity() string {
	parts := []string{"pid " + strconv.FormatUint(uint64(k.pid), 10)}
	if k.hasUID {
		parts = append(parts, "uid "+strconv.FormatUint(uint64(k.uid), 10))
	}
	if k.hasScore {
		parts = append(parts, "oom_score_adj "+strconv.Itoa(k.score))
	}
	return strings.Join(parts, ", ")
}

func (k *kill) memory() string {
	parts := make([]string, 0, 2)
	if k.anonKB > 0 {
		parts = append(parts, "anon-rss "+formatMemory(k.anonKB))
	}
	if k.totalKB > 0 {
		parts = append(parts, "total-vm "+formatMemory(k.totalKB))
	}
	return strings.Join(parts, ", ")
}

func (k *kill) location() string {
	if k.taskMemcg != "" {
		return k.taskMemcg
	}
	return k.oomMemcg
}

func formatMemory(kilobytes uint64) string {
	value := float64(kilobytes)
	unit := 0
	for value >= kilobytesPerUnit && unit < len(memoryUnits)-1 {
		value /= kilobytesPerUnit
		unit++
	}
	if unit == 0 {
		return strconv.FormatUint(kilobytes, 10) + " " + memoryUnits[0]
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + memoryUnits[unit]
}
