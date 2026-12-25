package kernel

import (
	"fmt"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	monitorLabel  = "Kernel"
	maxCauseBytes = 512
)

func alertTitle(server string) string {
	return "⚠ " + monitorLabel + " Monitor: " + server
}

func streamMessage(server string, failures int, cause error, alertAt time.Time) notify.Message {
	reason := "<nil>"
	if cause != nil {
		reason = printable.Clip(cause.Error(), maxCauseBytes)
	}
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    alertTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe kernel journal stream failed %d times in a row and keeps retrying with a growing delay.\nLast error: %s\nKernel events are not reported until the stream recovers.",
			alertAt.Format(time.DateTime), failures, reason),
	}
}

func oversizedMessage(server string, size, limit int64, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    alertTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nSkipped an oversized kernel journal record (%d bytes, limit %d bytes).\nMonitoring continues for subsequent kernel records.",
			alertAt.Format(time.DateTime), size, limit),
	}
}
