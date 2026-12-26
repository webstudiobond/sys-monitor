package storage

import (
	"strconv"
	"testing"
	"time"
)

func TestSortFaultsOrdersByClassThenDevice(t *testing.T) {
	t.Parallel()

	low, high := blockDeviceAt(2), blockDeviceAt(10)
	origin, pool := mapperDeviceAt(4), mapperDeviceAt(30)
	faults := []*fault{
		{device: low, class: classBlock},
		{class: classOther},
		{device: pool, class: classFilesystem},
		{device: high, class: classBlock},
		{device: origin, class: classFilesystem},
	}

	got := sortFaults(faults)
	want := [][2]string{
		{classBlock.label(), low},
		{classBlock.label(), high},
		{classFilesystem.label(), pool},
		{classFilesystem.label(), origin},
		{classOther.label(), ""},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d sorted faults, got %+v", len(want), got)
	}
	for index, current := range got {
		if current.class.label() != want[index][0] || current.device != want[index][1] {
			t.Fatalf("expected fault %d to be %v, got %q %q", index, want[index], current.class.label(), current.device)
		}
	}
}

func TestQuotedReturnsTheFirstMessageUntilTheFaultIsReported(t *testing.T) {
	t.Parallel()

	current := &fault{first: blockErrorAt(1, 1), latest: blockErrorAt(1, 2)}
	if got := current.quoted(); got != blockErrorAt(1, 1) {
		t.Fatalf("expected the message that opened the episode %q, got %q", blockErrorAt(1, 1), got)
	}

	current.next = startedAt.Add(time.Hour)
	if got := current.quoted(); got != blockErrorAt(1, 2) {
		t.Fatalf("expected the latest message %q, got %q", blockErrorAt(1, 2), got)
	}
}

func TestMarkReportedSchedulesTheNextSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		want     time.Duration
		wait     time.Duration
		escalate bool
	}{
		{name: "first report keeps the cooldown", wait: time.Hour, want: time.Hour},
		{name: "summary doubles the cooldown", wait: time.Hour, escalate: true, want: 2 * time.Hour},
		{name: "summary stops at a day", wait: 20 * time.Hour, escalate: true, want: maxCooldown},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			faults := []*fault{{wait: tc.wait, unreported: 3}, {wait: tc.wait, unreported: 1}}
			sink := &Sink{}
			sink.markReported(faults, startedAt, tc.escalate)

			for _, current := range faults {
				if current.unreported != 0 || !current.next.Equal(startedAt.Add(tc.want)) || current.wait != tc.want {
					t.Fatalf("expected the next summary after %s with nothing left to report, got %+v", tc.want, current)
				}
			}
		})
	}
}

func TestFreshListsOnlyFaultsThatWereNeverReported(t *testing.T) {
	t.Parallel()

	disk, data, journal := blockDeviceAt(3), mapperDeviceAt(5), mapperDeviceAt(6)
	sink := &Sink{faults: map[faultKey]*fault{
		{device: disk, class: classBlock}:      {device: disk, class: classBlock, unreported: 1},
		{device: data, class: classFilesystem}: {device: data, class: classFilesystem, unreported: 5, next: startedAt.Add(time.Hour)},
		{device: journal, class: classJournal}: {device: journal, class: classJournal, unreported: 2},
	}}

	got := sink.fresh()
	if len(got) != 2 || got[0] != sink.faults[faultKey{device: disk, class: classBlock}] ||
		got[1] != sink.faults[faultKey{device: journal, class: classJournal}] {
		t.Fatalf("expected only the faults that were never reported, in class order, got %+v", got)
	}
}

func TestAddCountsDevicesBeyondTheLimitTogether(t *testing.T) {
	t.Parallel()

	sink := &Sink{faults: map[faultKey]*fault{}, gap: testCooldown}
	for index := range maxFaults + 2 {
		sink.add(faultEvent{class: classBlock, device: "sd" + strconv.Itoa(index), text: blockErrorAt(1, 1)}, startedAt, startedAt, false)
	}

	if len(sink.faults) != maxFaults {
		t.Fatalf("expected the sink to track at most %d faults, got %d", maxFaults, len(sink.faults))
	}
	overflow := sink.faults[overflowKey]
	if overflow == nil || overflow.class != classOther || overflow.total != 3 || overflow.unreported != 3 || overflow.first != "" ||
		overflow.latest != "" || !overflow.firstAt.Equal(startedAt) || overflow.wait != testCooldown {
		t.Fatalf("expected the devices beyond the limit to be counted without their messages, got %+v", overflow)
	}
}

func TestAddMarksTheSinkAsReplayingForMissedErrors(t *testing.T) {
	t.Parallel()

	device := blockDeviceAt(26)
	key := faultKey{device: device, class: classBlock}
	sink := &Sink{faults: map[faultKey]*fault{}}
	sink.add(faultEvent{class: classBlock, device: device, text: blockErrorAt(1, 1), name: mapperNameAt(0)}, startedAt, startedAt, false)
	if sink.replaying {
		t.Fatal("expected a live error to leave the replay closed")
	}

	missedAt := startedAt.Add(-time.Hour)
	sink.add(faultEvent{class: classBlock, device: device, text: blockErrorAt(1, 2), name: mapperNameAt(9)}, missedAt, startedAt, true)
	current := sink.faults[key]
	if !sink.replaying || current == nil || current.total != 2 || current.unreported != 2 || !current.lastAt.Equal(missedAt) ||
		!current.seenAt.Equal(startedAt) || current.firstName != mapperNameAt(0) || current.latestName != mapperNameAt(9) {
		t.Fatalf("expected a replayed error to open the replay and join the fault of its device, got %+v, %t", current, sink.replaying)
	}
}
