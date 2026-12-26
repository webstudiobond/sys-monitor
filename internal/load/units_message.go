package load

import (
	"fmt"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxUnitLogBytes  = 1500
	maxUnitLineBytes = 300
)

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
