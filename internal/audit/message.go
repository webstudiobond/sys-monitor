package audit

import (
	"fmt"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	summaryListLimit = 20
	maxCauseBytes    = 512
)

func loginMessage(server string, current *login, at, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: notify.CategoryAudit,
		Title:    "🔐 SSH Login: " + server,
		Body: fmt.Sprintf("Alert Time: %s\n\nUser: %s\nIP Address: %s\nLogin Time: %s\nAuth: %s",
			alertAt.Format(time.DateTime), current.user, current.host, at.Format(time.DateTime), current.auth()),
	}
}

func summaryMessage(server string, downtime time.Duration, batch *loginBatch, alertAt time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Alert Time: %s\nFirst Login: %s\nDowntime: %s\nLogins while the monitor was down: %d\n",
		alertAt.Format(time.DateTime), batch.firstAt.Format(time.DateTime), downtime.Round(time.Second), batch.total)
	writeLoginBatch(&body, batch)

	return notify.Message{
		Category: notify.CategoryAudit,
		Title:    "🔐 Missed SSH Logins: " + server,
		Body:     strings.TrimRight(body.String(), "\n"),
	}
}

func overflowMessage(server string, batch *loginBatch, alertAt time.Time) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Alert Time: %s\nFirst Login: %s\nAdditional logins while delivery was delayed: %d\n",
		alertAt.Format(time.DateTime), batch.firstAt.Format(time.DateTime), batch.total)
	writeLoginBatch(&body, batch)

	return notify.Message{
		Category: notify.CategoryAudit,
		Title:    "🔐 Additional SSH Logins: " + server,
		Body:     strings.TrimRight(body.String(), "\n"),
	}
}

func writeLoginBatch(body *strings.Builder, batch *loginBatch) {
	if batch.total > len(batch.latest) {
		fmt.Fprintf(body, "Showing the latest %d.\n", len(batch.latest))
	}
	body.WriteString("\n")
	for _, item := range batch.latest {
		fmt.Fprintf(body, "%s %s from %s (%s)\n", item.at.Format(time.TimeOnly), item.current.user, item.current.host, item.current.method)
	}
}

func monitorAlertTitle(server string) string {
	return "⚠ SSH Monitor: " + server
}

func streamMessage(server string, failures int, cause error, alertAt time.Time) notify.Message {
	reason := "<nil>"
	if cause != nil {
		reason = printable.Clip(cause.Error(), maxCauseBytes)
	}
	return notify.Message{
		Category: notify.CategoryAudit,
		Title:    monitorAlertTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nThe SSH journal stream failed %d times in a row and keeps retrying with a growing delay.\nLast error: %s\nLogins are not reported until the stream recovers.",
			alertAt.Format(time.DateTime), failures, reason),
	}
}

func oversizedMessage(server string, size, limit int64, alertAt time.Time) notify.Message {
	return notify.Message{
		Category: notify.CategoryAudit,
		Title:    monitorAlertTitle(server),
		Body: fmt.Sprintf("Alert Time: %s\n\nSkipped an oversized SSH journal record (%d bytes, limit %d bytes).\nMonitoring continues for subsequent journal records.",
			alertAt.Format(time.DateTime), size, limit),
	}
}
