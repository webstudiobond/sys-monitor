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
	observedAt time.Time
	savedAt    time.Time
	stoppedAt  *time.Time
	id         string
	uptime     time.Duration
	hasUptime  bool
}

func newChange(running boot, saved *state.State, now time.Time) change {
	return change{
		observedAt: now,
		savedAt:    saved.SavedAt,
		stoppedAt:  saved.StoppedAt,
		id:         running.id,
		uptime:     running.uptime,
		hasUptime:  running.hasUptime,
	}
}

func heartbeatOf(savedAt, bootedAt time.Time) time.Time {
	if savedAt.IsZero() || (!bootedAt.IsZero() && !savedAt.Before(bootedAt)) {
		return time.Time{}
	}
	return savedAt
}

func rebootMessage(server string, event *change, now time.Time) notify.Message {
	elapsed := max(now.Sub(event.observedAt), 0)
	startedAt := now.Add(-elapsed)

	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\nBoot ID: %s", now.Format(time.DateTime), event.id)
	var bootTime time.Time
	if event.hasUptime {
		currentUptime := event.uptime + elapsed
		bootTime = now.Add(-currentUptime)
		fmt.Fprintf(&body, "\nBoot Time: %s\nUptime: %s", bootTime.Format(time.DateTime), formatDuration(currentUptime))
	}
	if heartbeat := heartbeatOf(event.savedAt, bootTime); !heartbeat.IsZero() {
		fmt.Fprintf(&body, "\nDowntime: %s\nLast Heartbeat: %s",
			formatDuration(startedAt.Sub(heartbeat)), heartbeat.Format(time.DateTime))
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
