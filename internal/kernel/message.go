package kernel

import (
	"fmt"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func alertTitle(label, server string) string {
	return "⚠ " + label + " Monitor: " + server
}

func streamMessage(category notify.Category, label, server string, failures int, cause error, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: category,
		Title:    alertTitle(label, server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe kernel journal stream failed %d times in a row and keeps retrying with a growing delay.\nLast error: %v\nKernel events are not reported until the stream recovers.",
			alertAt.Format(time.DateTime), failures, cause),
	}
}

func oversizedMessage(category notify.Category, label, server string, size, limit int64, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: category,
		Title:    alertTitle(label, server),
		Body: fmt.Sprintf("Alert Time: %s\n\nSkipped an oversized kernel journal record (%d bytes, limit %d bytes).\nMonitoring continues for subsequent kernel records.",
			alertAt.Format(time.DateTime), size, limit),
	}
}
