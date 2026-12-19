package reboot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/state"
)

type change struct {
	bootedAt  time.Time
	started   time.Time
	heartbeat time.Time
	stoppedAt *time.Time
	id        string
}

func newChange(running boot, saved *state.State, now time.Time) change {
	var bootedAt time.Time
	if running.hasUptime {
		bootedAt = now.Add(-running.uptime)
	}
	return change{
		id:        running.id,
		bootedAt:  bootedAt,
		started:   now,
		heartbeat: heartbeatOf(saved.SavedAt, bootedAt),
		stoppedAt: saved.StoppedAt,
	}
}

func heartbeatOf(savedAt, bootedAt time.Time) time.Time {
	if savedAt.IsZero() || (!bootedAt.IsZero() && !savedAt.Before(bootedAt)) {
		return time.Time{}
	}
	return savedAt
}

func rebootMessage(server string, event *change, now time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nBoot ID: %s", now.Format(time.DateTime), event.id)
	if !event.bootedAt.IsZero() {
		fmt.Fprintf(&body, "\nBoot Time: %s\nUptime: %s", event.bootedAt.Format(time.DateTime), formatDuration(now.Sub(event.bootedAt)))
	}
	if !event.heartbeat.IsZero() {
		fmt.Fprintf(&body, "\nDowntime: %s\nLast Heartbeat: %s",
			formatDuration(event.started.Sub(event.heartbeat)), event.heartbeat.Format(time.DateTime))
	}

	body.WriteString("\nShutdown: ")
	clean := event.stoppedAt != nil
	if clean {
		fmt.Fprintf(&body, "daemon stopped cleanly at %s", event.stoppedAt.Format(time.DateTime))
	} else {
		body.WriteString("no clean daemon stop was recorded")
	}

	title := "🔄 Reboot: " + server
	if !clean {
		title = "🚨 Unexpected Reboot: " + server
	}
	return notify.Message{
		Category: notify.CategoryReboot,
		ID:       event.id,
		Title:    title,
		Body:     body.String(),
	}
}

func formatDuration(elapsed time.Duration) string {
	rest := max(elapsed, 0)
	days := int64(rest / (24 * time.Hour))
	rest %= 24 * time.Hour
	hours := int64(rest / time.Hour)
	rest %= time.Hour
	minutes := int64(rest / time.Minute)
	rest %= time.Minute
	seconds := int64(rest / time.Second)
	switch {
	case days > 0:
		return unit(days, "d") + unit(hours, "h")
	case hours > 0:
		return unit(hours, "h") + unit(minutes, "m")
	case minutes > 0:
		return unit(minutes, "m") + unit(seconds, "s")
	default:
		return unit(seconds, "s")
	}
}

func unit(value int64, suffix string) string {
	return strconv.FormatInt(value, 10) + suffix
}
