package storage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

func TestClassifyMatchesVerifiedKernelErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		device string
		line   string
		class  errorClass
	}{
		{name: "ext4 error", class: classFilesystem, device: "dm-0", line: fsErrorAt(0, 0)},
		{name: "ext4 warning", class: classFilesystem, device: "sda2", line: "EXT4-fs warning (device sda2-8): ext4_end_bio:343: I/O error 10 writing to inode 1234 starting block 20480"},
		{name: "ext4 remounts read-only", class: classFilesystem, device: "dm-1", line: "EXT4-fs (dm-1-8): Remounting filesystem read-only"},
		{name: "ext4 remounts read-only in lower case", class: classFilesystem, device: "sdd1", line: "EXT4-fs (sdd1): remounting filesystem read-only"},
		{name: "ext4 mounts with errors", class: classFilesystem, device: "vda1", line: fsMountsWithErrors()},
		{name: "ext4 superblock I/O error", class: classFilesystem, device: "dm-2", line: "EXT4-fs (dm-2-8): previous I/O error to superblock detected"},
		{name: "ext4 journal", class: classFilesystem, device: "dm-3", line: "EXT4-fs (dm-3-8): error loading journal"},
		{name: "ext4 mount failed", class: classFilesystem, device: "dm-4", line: "EXT4-fs (dm-4-8): mount failed"},
		{name: "ext4 group descriptors", class: classFilesystem, device: "dm-5", line: "EXT4-fs (dm-5-8): group descriptors corrupted!"},
		{name: "ext4 geometry", class: classFilesystem, device: "sdb1", line: "EXT4-fs (sdb1-8): bad geometry: block count 256 exceeds size of device (2 blocks)"},
		{name: "journal abort", class: classJournal, device: "dm-6", line: journalAbortAt(6)},
		{name: "journal flush errors", class: classJournal, device: "dm-7", line: "JBD2: Detected IO errors while flushing file data on dm-7-8"},
		{name: "dirty metadata buffer", class: classJournal, device: "sdc1", line: "JBD2: Spotted dirty metadata buffer (dev = sdc1-8, blocknr = 1234). There's a risk of filesystem corruption in case of system crash."},
		{name: "journal superblock update", class: classJournal, device: "dm-9", line: "JBD2: I/O error when updating journal superblock for dm-9-8."},
		{name: "journal superblock missing", class: classJournal, line: "JBD2: no valid journal superblock found"},
		{name: "journal checksum", class: classJournal, line: journalChecksumError()},
		{name: "journal recovery failed", class: classJournal, line: "JBD2: journal recovery failed"},
		{name: "journal I/O error", class: classJournal, line: "JBD2: IO error 5 recovering block 12 in log"},
		{name: "journal reset failed", class: classJournal, line: "JBD2: journal reset failed"},
		{name: "journal superblock I/O error", class: classJournal, device: "dm-21", line: "JBD2: previous I/O error detected for journal superblock update for dm-21-8."},
		{name: "corrupt journal transaction", class: classJournal, device: "dm-22", line: "JBD2: journal transaction 7 on dm-22-8 is corrupt."},
		{name: "corrupted journal superblock", class: classJournal, line: "JBD2: corrupted journal superblock"},
		{name: "bad journal block", class: classJournal, line: "JBD2: bad block at offset 12"},
		{name: "unreadable journal block", class: classJournal, line: "JBD2: Failed to read block at offset 12"},
		{name: "journal scan failed", class: classJournal, line: "JBD2: error 5 scanning journal"},
		{name: "invalid checksum while replaying", class: classJournal, line: "JBD2: Invalid checksum recovering block 12 in log"},
		{name: "invalid checksum in a transaction", class: classJournal, line: "JBD2: Invalid checksum found in transaction 7"},
		{name: "block I/O", class: classBlock, device: "sda", line: blockErrorAt(0, 0)},
		{name: "critical medium", class: classBlock, device: "vdb", line: "critical medium error, dev vdb, sector 1234 op 0x1:(write) flags 0x0 phys_seg 1 prio class 0"},
		{name: "critical target", class: classBlock, device: "nvme0n1", line: "critical target error, dev nvme0n1, sector 8 op 0x1:(write) flags 0x0 phys_seg 1 prio class 0"},
		{name: "critical space allocation", class: classBlock, device: "dm-11", line: "critical space allocation error, dev dm-11, sector 16 op 0x1:(write) flags 0x0 phys_seg 1 prio class 0"},
		{name: "legacy blk_update_request", class: classBlock, device: "vdc", line: "blk_update_request: I/O error, dev vdc, sector 64 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0"},
		{name: "legacy print_req_error", class: classBlock, device: "vdd", line: "print_req_error: critical medium error, dev vdd, sector 5 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0"},
		{name: "legacy end_request", class: classBlock, device: "sde", line: "end_request: I/O error, dev sde, sector 96 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0"},
		{name: "buffer I/O", class: classBlock, device: "vda2", line: "Buffer I/O error on dev vda2, logical block 4096, async page read"},
		{name: "snapshot invalidated", class: classMapper, line: snapshotInvalidated()},
		{name: "snapshot overflowed", class: classMapper, line: "device-mapper: snapshots: Snapshot overflowed: Unable to allocate exception."},
		{name: "snapshot merge shut down", class: classMapper, line: "device-mapper: snapshots: Write error in exception store: shutting down merge"},
		{name: "snapshot marked invalid", class: classMapper, line: "device-mapper: snapshots: Snapshot is marked invalid."},
		{name: "snapshot cannot merge", class: classMapper, line: "device-mapper: snapshots: Snapshot is invalid: can't merge"},
		{name: "snapshot corruption", class: classMapper, line: "device-mapper: snapshots: Corruption detected: exception for block 2048 is on disk but not in memory"},
		{name: "thin transaction aborted", class: classMapper, device: mapperDeviceAt(5), line: thinMessage(deviceNumberAt(5), "aborting current metadata transaction")},
		{name: "thin out of space", class: classMapper, line: "device-mapper: thin: provision_block: alloc_data_block() failed: error = -28"},
		{name: "thin lookup failed", class: classMapper, line: "device-mapper: thin: process_bio: dm_thin_find_block() failed: error = -5"},
		{name: "thin pool needs repair", class: classMapper, device: mapperDeviceAt(6), line: thinMessage(deviceNumberAt(6), "unable to switch pool to write mode until repaired.")},
		{name: "thin abort failed", class: classMapper, device: mapperDeviceAt(7), line: thinMessage(deviceNumberAt(7), "failed to abort metadata transaction")},
		{name: "thin needs check", class: classMapper, device: mapperDeviceAt(8), line: thinMessage(deviceNumberAt(8), "failed to set 'needs_check' flag in metadata")},
		{name: "thin metadata operation failed", class: classMapper, device: mapperDeviceAt(9), line: thinMessage(deviceNumberAt(9), "metadata operation 'dm_pool_commit_metadata' failed: error = -5")},
		{name: "thin bio unserviceable", class: classMapper, line: "device-mapper: thin: bio unserviceable, yet pool is in PM_WRITE mode"},
		{name: "thin out of metadata blocks", class: classMapper, line: "device-mapper: thin: Could not get free metadata blocks"},
		{name: "thin pool full", class: classMapper, line: "device-mapper: thin: No free metadata blocks"},
		{name: "thin data device too small", class: classMapper, device: mapperDeviceAt(10), line: thinMessage(deviceNumberAt(10), "pool target (1024 blocks) too small: expected 2048")},
		{name: "thin metadata device too small", class: classMapper, device: mapperDeviceAt(11), line: thinMessage(deviceNumberAt(11), "metadata device (256 blocks) too small: expected 512")},
		{name: "thin data device size unknown", class: classMapper, device: mapperDeviceAt(12), line: thinMessage(deviceNumberAt(12), "failed to retrieve data device size")},
		{name: "thin metadata device size unknown", class: classMapper, device: mapperDeviceAt(20), line: thinMessage(deviceNumberAt(20), "failed to retrieve metadata device size")},
		{name: "thin cannot grow", class: classMapper, device: mapperDeviceAt(13), line: thinMessage(deviceNumberAt(13), "unable to grow the data device until repaired.")},
		{name: "thin cannot grow its metadata", class: classMapper, device: mapperDeviceAt(21), line: thinMessage(deviceNumberAt(21), "unable to grow the metadata device until repaired.")},
		{name: "thin discard overflow", class: classMapper, line: "device-mapper: thin: Discard doesn't respect bio prison limits"},
		{name: "table device missing", class: classMapper, device: mapperDeviceAt(14), line: tableMessage(deviceNumberAt(14), "linear", "Device lookup failed (-ENOENT)")},
		{name: "table unknown target", class: classMapper, device: mapperDeviceAt(15), line: tableMessage(deviceNumberAt(15), "xyz", "unknown target type")},
		{name: "table gap", class: classMapper, device: mapperDeviceAt(16), line: tableMessage(deviceNumberAt(16), "crypt", "Gap in table (-22)")},
		{name: "table preresume failed", class: classMapper, device: mapperDeviceAt(17), line: tableMessage(deviceNumberAt(17), "crypt", "preresume failed, error = -5")},
		{name: "table load rejected", class: classMapper, line: "device-mapper: table: table load rejected: immutable target is required"},
		{name: "table device too small", class: classMapper, device: mapperDeviceAt(18), line: tableMessage(deviceNumberAt(18), "sdb1", "too small for target: start=0, len=2048, dev_size=1024")},
		{name: "table device lost", class: classMapper, device: mapperDeviceAt(19), line: tableMessage(deviceNumberAt(19), "device", "sdb1 not in table devices list")},
		{name: "table without a name", class: classMapper, line: "device-mapper: table: Inconsistent table: different target types can't be mixed up"},
		{name: "ioctl table", class: classMapper, line: ioctlTableError()},
		{name: "ioctl device removed", class: classMapper, line: "device-mapper: ioctl: device has been removed from the dev hash table."},
		{name: "ioctl target missing", class: classMapper, line: "device-mapper: ioctl: unable to find target"},
		{name: "ioctl queue", class: classMapper, line: "device-mapper: ioctl: unable to set up device queue for new table."},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, matched := classify(tc.line)
			if !matched || got.class != tc.class || got.device != tc.device || got.text != tc.line {
				t.Fatalf("expected a %s error of %q, got %+v", classLabels[tc.class], tc.device, got)
			}
		})
	}
}

func TestClassifyIgnoresRoutineKernelNoise(t *testing.T) {
	t.Parallel()

	lines := []string{
		"EXT4-fs (dm-3): mounted filesystem on dm-3.",
		snapshotMountedReadOnly(),
		"EXT4-fs (dm-3): unmounting filesystem.",
		"EXT4-fs (dm-3): unmounting filesystem 00000000-0000-0000-0000-000000000001.",
		"EXT4-fs (dm-3): re-mounted 00000000-0000-0000-0000-000000000001 r/w.",
		"EXT4-fs (dm-3): recovery complete",
		"EXT4-fs (dm-3): orphan cleanup on readonly fs",
		"EXT4-fs (dm-3): 12 orphan inode(s) deleted",
		"EXT4-fs (dm-3): warning: maximal mount count reached, running e2fsck is recommended",
		"EXT4-fs (dm-3): warning: checktime reached, running e2fsck is recommended",
		"EXT4-fs (dm-3): initial error at time 1765948800: ext4_journal_check_start:83: Detected aborted journal",
		"overlayfs: failed to create directory /srv/docker/overlay2/3f/work: mounting read-only",
		"systemd[1]: Successfully made /usr/ read-only.",
		"device-mapper: ioctl: 4.48.0-ioctl (2023-03-01) initialised: dm-devel@lists.linux.dev",
		"device-mapper: uevent: version 1.0.3",
		"device-mapper: core: CONFIG_IMA_DISABLE_HTABLE is enabled. All dm targets supporting I/O will have their integrity verified.",
		"device-mapper: table: 253:0: linear: adding target device (start sect 0 len 100) caused an alignment inconsistency: physical_block_size=512, logical_block_size=512, alignment_offset=0, start=0",
		"device-mapper: thin: 253:1: reached low water mark for data device: sending event.",
		"device-mapper: thin: Metadata device sdb1 is larger than 33554432 sectors: excess space will not be used.",
		"ata1.00: failed command: READ FPDMA QUEUED",
		"ata1.00: exception Emask 0x0 SAct 0x0 SErr 0x0 action 0x0",
		"nvme nvme0: I/O tagged (12) QID (3) timeout, aborting",
		"md/raid1:md1: Disk failure on sdb1, disabling device.",
		"XFS (dm-1): xfs_log_force: error 5 retained.",
		"BTRFS error (device dm-1): btree write IO error at logical 0 on dev dm-1",
		"sd 0:0:0:0: [sda] tag#0 FAILED Result: hostbyte=DID_BAD_TARGET driverbyte=DRIVER_OK",
		containerLinkEvent(),
		"JBD2: Find incomplete commit block in transaction 7 block 2048",
		"virtio_blk virtio2: 2/0/0 default/read/poll queues",
		"systemd-tmpfiles[312]: Failed to validate path /srv/tmp",
	}

	for _, line := range lines {
		if got, matched := classify(line); matched {
			t.Errorf("expected %q to stay unnoticed, got %+v", line, got)
		}
	}
}

func TestClassifyIgnoresOpticalAndLoopDevices(t *testing.T) {
	t.Parallel()

	lines := []string{
		"blk_update_request: I/O error, dev sr0, sector 64 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0",
		"critical medium error, dev sr1, sector 5 op 0x0:(read) flags 0x0 phys_seg 1 prio class 0",
		"Buffer I/O error on dev loop0, logical block 8, lost page sync write",
		"Buffer I/O error on dev loop12p3, logical block 8, lost page sync write",
		"EXT4-fs error (device loop0-8): ext4_find_entry:1578: inode #2: comm app: reading directory lblock 0",
		"Aborting journal on device loop0p1-8.",
		"JBD2: I/O error when updating journal superblock for sr0-8.",
	}

	for _, line := range lines {
		if got, matched := classify(line); matched {
			t.Errorf("expected %q to stay unnoticed, got %+v", line, got)
		}
	}
}

func TestClassifyKeepsErrorsWithoutAKnownDevice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
	}{
		{name: "unnamed block device", line: unnamedBlockError()},
		{name: "device with spaces", line: fsErrorPrefix() + "dm 0-8): ext4_find_entry:1578: inode #2: comm app"},
		{name: "device name too long", line: fsErrorPrefix() + "dm-" + strings.Repeat("1", 40) + "-8): ext4_journal_check_start:83: Detected aborted journal"},
		{name: "device number too long", line: tableMessage("253:"+strings.Repeat("1", 40), "linear", "Device lookup failed (-ENOENT)")},
		{name: "table target without device number", line: "device-mapper: table: linear: Device lookup failed (-ENOENT)"},
		{name: "thin non-numeric prefix", line: "device-mapper: thin: commit_pool: aborting current metadata transaction"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, matched := classify(tc.line)
			if !matched || got.device != "" {
				t.Fatalf("expected an error without a device, got %+v", got)
			}
		})
	}
}

func deviceNumberAt(index int) string {
	return fmt.Sprintf("253:%d", index)
}

func thinMessage(device, text string) string {
	return "device-mapper: thin: " + device + ": " + text
}

func tableMessage(device, target, text string) string {
	return "device-mapper: table: " + device + ": " + target + ": " + text
}

func TestClassifyClipsLongMessages(t *testing.T) {
	t.Parallel()

	line := fsErrorAt(0, 0) + " " + strings.Repeat("x", 400)
	got, matched := classify(line)
	if !matched || got.text != printable.Clip(line, textLimit) || len(got.text) != textLimit {
		t.Fatalf("expected the message clipped to %d bytes, got %q", textLimit, got.text)
	}
}

func TestJournalDeviceKeepsNamesWithoutTheJournalSuffix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input string
		want  string
	}{
		{input: mapperDeviceAt(3) + "-8", want: mapperDeviceAt(3)},
		{input: "sda2-8", want: "sda2"},
		{input: mapperDeviceAt(8), want: mapperDeviceAt(8)},
		{input: "vg-8-lv", want: "vg-8-lv"},
		{input: "-8", want: "-8"},
		{input: blockDeviceAt(7) + "1", want: blockDeviceAt(7) + "1"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()

			if got := journalDevice(tc.input); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestErrorClassLabels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		label string
		class errorClass
	}{
		{class: classBlock, label: "Block I/O"},
		{class: classFilesystem, label: "Filesystem"},
		{class: classJournal, label: "Journal"},
		{class: classMapper, label: "Device mapper"},
		{class: classOther, label: "Other"},
	}

	for _, tc := range tests {
		if got := tc.class.label(); got != tc.label {
			t.Fatalf("expected class %d to be labelled %q, got %q", tc.class, tc.label, got)
		}
	}
}
