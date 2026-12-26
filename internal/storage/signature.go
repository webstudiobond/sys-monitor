package storage

import (
	"regexp"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const textLimit = 240

type errorClass uint8

const (
	classBlock errorClass = iota
	classFilesystem
	classJournal
	classMapper
	classOther
)

var classLabels = [...]string{"Block I/O", "Filesystem", "Journal", "Device mapper", "Other"}

func (c errorClass) label() string {
	return classLabels[c]
}

type faultEvent struct {
	device string
	text   string
	name   string
	class  errorClass
}

type signature struct {
	match *regexp.Regexp
	class errorClass
}

var (
	deviceToken   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,32}$`)
	ignoredDevice = regexp.MustCompile(`^(?:sr\d+|loop\d+(?:p\d+)?)$`)
	deviceNumber  = regexp.MustCompile(`^\d+:(\d+)$`)

	signatures = []signature{
		{class: classFilesystem, match: regexp.MustCompile(`^EXT4-fs (?:error|warning) \(device ([^)]+)\):`)},
		{class: classFilesystem, match: regexp.MustCompile(`(?i)^EXT4-fs \(([^)]+)\): .*(?:remounting filesystem read-only|previous I/O error to superblock detected|error loading journal|mount failed|group descriptors corrupted|bad geometry|mounting fs with errors)`)},
		{class: classJournal, match: regexp.MustCompile(`^Aborting journal on device ([^.\s]+)\.`)},
		{class: classJournal, match: regexp.MustCompile(`^JBD2: (?:Detected IO errors while flushing file data on (\S+)|Spotted dirty metadata buffer \(dev = ([^,)]+)|I/O error when updating journal superblock for ([^.\s]+)\.|previous I/O error detected for journal superblock update for ([^.\s]+)\.|journal transaction \d+ on ([^.\s]+) is corrupt\.)`)},
		{class: classJournal, match: regexp.MustCompile(`^JBD2: (?:no valid journal superblock found|journal checksum error|journal recovery failed|journal reset failed|corrupted journal superblock|bad block at offset \d+|Failed to read block at offset \d+|error -?\d+ scanning journal|IO error -?\d+ recovering block|Invalid checksum (?:recovering block \d+ in log|found in transaction \d+))`)},
		{class: classBlock, match: regexp.MustCompile(`^(?:(?:blk_update_request|print_req_error|end_request): )?(?:I/O error|critical (?:medium|target|space allocation) error), dev ([^,]+), sector \d+`)},
		{class: classBlock, match: regexp.MustCompile(`^Buffer I/O error on dev ([^,]+), logical block \d+`)},
		{class: classMapper, match: regexp.MustCompile(`^device-mapper: snapshots: (?:Invalidating snapshot|Snapshot (?:overflowed|is invalid|is marked invalid)|Corruption detected|.+: shutting down merge)`)},
		{class: classMapper, match: regexp.MustCompile(`^device-mapper: thin: (?:(\S+): )?(?:aborting current metadata transaction|failed to abort metadata transaction|failed to set 'needs_check' flag in metadata|metadata operation '|bio unserviceable|unable to switch pool to write mode until repaired|Could not get free metadata blocks|No free metadata blocks|(?:pool target|metadata device) \(\d+ blocks\) too small: expected \d+|failed to retrieve (?:data|metadata) device size|unable to grow the (?:data|metadata) device until repaired|Discard doesn't respect bio prison limits)`)},
		{class: classMapper, match: regexp.MustCompile(`^device-mapper: thin: (?:\S+: )?(?:alloc_data_block\(\) failed|dm_thin_find_block\(\) failed)`)},
		{class: classMapper, match: regexp.MustCompile(`^device-mapper: table: (?:(\d+:\d+): )?.*\b(?:unknown target type|Device lookup failed|Gap in table|preresume failed|table load rejected|Inconsistent table|too small for target|not in table devices list)`)},
		{class: classMapper, match: regexp.MustCompile(`^device-mapper: ioctl: (?:error adding target to table|unable to find target|device has been removed from the dev hash table|unable to set up device queue for new table)`)},
	}
)

func classify(message string) (faultEvent, bool) {
	for _, sig := range signatures {
		groups := sig.match.FindStringSubmatch(message)
		if groups == nil {
			continue
		}
		device := strings.TrimSpace(firstGroup(groups))
		if sig.class == classMapper {
			device = numberedDevice(device)
		} else {
			device = journalDevice(device)
		}
		if ignoredDevice.MatchString(device) {
			return faultEvent{}, false
		}
		if !deviceToken.MatchString(device) {
			device = ""
		}
		return faultEvent{class: sig.class, device: device, text: printable.Clip(message, textLimit)}, true
	}
	return faultEvent{}, false
}

func numberedDevice(name string) string {
	if match := deviceNumber.FindStringSubmatch(name); match != nil {
		return "dm-" + match[1]
	}
	return ""
}

func firstGroup(groups []string) string {
	for _, group := range groups[1:] {
		if group != "" {
			return group
		}
	}
	return ""
}

func journalDevice(name string) string {
	if base, found := strings.CutSuffix(name, "-8"); found && base != "" && base != "dm" {
		return base
	}
	return name
}
