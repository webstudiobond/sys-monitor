package storage

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/notify"
)

const (
	errorTitle  = "🗄 Storage Error: "
	errorsTitle = "🗄 Storage Errors: "
	indent      = "  "
)

type reportKind uint8

const (
	burstReport reportKind = iota
	replayReport
	digestReport
	closingReport
)

func (k reportKind) digest() bool {
	return k == digestReport || k == closingReport
}

func faultMessage(server string, faults []*fault, kind reportKind, downtime time.Duration, now time.Time, locate func(*fault) string) notify.Message {
	var body strings.Builder
	fmt.Fprintf(&body, "Time: %s\n", now.Format(time.DateTime))
	if downtime > 0 {
		fmt.Fprintf(&body, "Downtime: %s\n", downtime.Round(time.Second))
	}
	for _, current := range faults {
		fmt.Fprintf(&body, "\n%s: ", locate(current))
		writeCounts(&body, current, now, kind == closingReport)
		if text := current.quoted(); text != "" {
			fmt.Fprintf(&body, "%s%s\n", indent, text)
		}
	}

	title := errorTitle + server
	if kind.digest() {
		title = errorsTitle + server
	}
	return notify.Message{
		Category: notify.CategoryStorage,
		ID:       rand.Text(),
		Title:    title,
		Body:     strings.TrimRight(body.String(), "\n"),
	}
}

func writeCounts(out *strings.Builder, current *fault, now time.Time, closing bool) {
	if current.next.IsZero() {
		fmt.Fprintf(out, "%s, %s\n", count(current.unreported), span(current.firstAt, current.lastAt, now))
		return
	}
	fmt.Fprintf(out, "%s since the last report, %d in total, the last one at %s",
		count(current.unreported), current.total, stamp(current.lastAt, now))
	if closing {
		out.WriteString(", then quiet")
	}
	out.WriteString("\n")
}

func count(messages int) string {
	if messages == 1 {
		return "1 message"
	}
	return strconv.Itoa(messages) + " messages"
}

func stampLayout(at, now time.Time) string {
	if at.Year() == now.Year() && at.YearDay() == now.YearDay() {
		return time.TimeOnly
	}
	return time.DateTime
}

func stamp(at, now time.Time) string {
	return at.Format(stampLayout(at, now))
}

func span(first, last, now time.Time) string {
	layout := stampLayout(first, now)
	if later := stampLayout(last, now); later == time.DateTime {
		layout = later
	}
	return first.Format(layout) + " - " + last.Format(layout)
}
