package kernel

import (
	"fmt"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const monitorLabel = "Kernel"

func alertTitle(server string) string {
	return "⚠ " + monitorLabel + " Monitor: " + server
}

func streamMessage(server string, failures int, cause error, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: notify.CategoryHealthcheck,
		Title:    alertTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe kernel journal stream failed %d times in a row and keeps retrying with a growing delay.\nLast error: %v\nKernel events are not reported until the stream recovers.",
			alertAt.Format(time.DateTime), failures, cause),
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
