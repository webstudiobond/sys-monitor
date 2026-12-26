package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildDiskDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildDisk(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := DiskConfig{
		CheckInterval:     defaultDiskCheckInterval,
		Cooldown:          defaultDiskCooldown,
		EscalationStepPct: defaultDiskEscalationStep,
		Mounts:            []DiskMountConfig{{Path: "/"}},
		ReadOnly:          ReadOnlyConfig{Enabled: true, CheckInterval: defaultReadOnlyInterval},
	}
	if cfg.CheckInterval != want.CheckInterval || cfg.Cooldown != want.Cooldown ||
		cfg.EscalationStepPct != want.EscalationStepPct || !slices.Equal(cfg.Mounts, want.Mounts) || cfg.ReadOnly != want.ReadOnly {
		t.Fatalf("expected default disk config %+v, got %+v", want, cfg)
	}
}

func TestLoadFileParsesDiskConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"disk": {
    "check_interval": "2m",
    "cooldown": "0s",
    "escalation_step_pct": 10,
    "read_only": {"enabled": false, "check_interval": "45s"},
    "mounts": [
      {"path": "/", "threshold_pct": 85, "inode_threshold_pct": 90},
      {"path": "/home"},
      {"path": "/srv/data", "threshold_pct": null, "inode_threshold_pct": null},
      {"path": "/srv/mail", "inode_threshold_pct": 95},
      {"path": "/mnt/snapshot", "read_only": true}
    ]
  },
  "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Disk.CheckInterval != 2*time.Minute || cfg.Disk.Cooldown != 0 || cfg.Disk.EscalationStepPct != 10 {
		t.Fatalf("unexpected disk settings: %+v", cfg.Disk)
	}
	if cfg.Disk.ReadOnly != (ReadOnlyConfig{Enabled: false, CheckInterval: 45 * time.Second}) {
		t.Fatalf("expected the read-only monitor to be switched off with its own interval, got %+v", cfg.Disk.ReadOnly)
	}
	wantMounts := []DiskMountConfig{
		{Path: "/", ThresholdPct: 85, InodeThresholdPct: 90},
		{Path: "/home"},
		{Path: "/srv/data"},
		{Path: "/srv/mail", InodeThresholdPct: 95},
		{Path: "/mnt/snapshot", ReadOnly: true},
	}
	if !slices.Equal(cfg.Disk.Mounts, wantMounts) {
		t.Fatalf("expected mounts %+v, got %+v", wantMounts, cfg.Disk.Mounts)
	}
}

func TestLoadFileKeepsReadOnlyMonitoringOnWhenOmitted(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"disk": {"mounts": [{"path": "/"}]}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := (ReadOnlyConfig{Enabled: true, CheckInterval: 30 * time.Second}); cfg.Disk.ReadOnly != want {
		t.Fatalf("expected an existing configuration to gain read-only monitoring with %+v, got %+v", want, cfg.Disk.ReadOnly)
	}

	for _, enabled := range []string{`"enabled": true`, `"check_interval": "1h"`, `"enabled": true, "check_interval": "10s"`} {
		doc = mutateConfig(t, `"load": {`, `"disk": {"read_only": {`+enabled+`}, "mounts": [{"path": "/"}]}, "load": {`)
		cfg, err = loadFromDir(t.Context(), writeTrustedConfig(t, doc))
		if err != nil {
			t.Fatalf("unexpected error for %s: %v", enabled, err)
		}
		if !cfg.Disk.ReadOnly.Enabled {
			t.Fatalf("expected read-only monitoring to stay on for %s, got %+v", enabled, cfg.Disk.ReadOnly)
		}
	}
	if cfg.Disk.ReadOnly.CheckInterval != 10*time.Second {
		t.Fatalf("expected the lower bound of the interval to be accepted, got %+v", cfg.Disk.ReadOnly)
	}
}

func TestDiskMountConfigAlertsEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		mount DiskMountConfig
		want  bool
	}{
		{name: "display only", mount: DiskMountConfig{Path: "/"}},
		{name: "space threshold", mount: DiskMountConfig{ThresholdPct: 85}, want: true},
		{name: "inode threshold", mount: DiskMountConfig{InodeThresholdPct: 90}, want: true},
		{name: "both thresholds", mount: DiskMountConfig{ThresholdPct: 85, InodeThresholdPct: 90}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.mount.AlertsEnabled(); got != tc.want {
				t.Fatalf("expected AlertsEnabled %v for %+v, got %v", tc.want, tc.mount, got)
			}
		})
	}
}

func TestLoadFileRejectsInvalidDiskConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		disk    string
		wantErr string
	}{
		{name: "empty mounts", disk: `"mounts": []`, wantErr: "must contain at least one mount"},
		{
			name:    "too many mounts",
			disk:    `"mounts": [{"path":"/a"},{"path":"/b"},{"path":"/c"},{"path":"/d"},{"path":"/e"},{"path":"/f"},{"path":"/g"},{"path":"/h"},{"path":"/i"}]`,
			wantErr: "at most 8 mounts",
		},
		{name: "empty path", disk: `"mounts": [{"path": ""}]`, wantErr: "must not be empty"},
		{name: "relative path", disk: `"mounts": [{"path": "home"}]`, wantErr: "absolute path"},
		{name: "trailing slash", disk: `"mounts": [{"path": "/home/"}]`, wantErr: "canonical path"},
		{name: "dotdot segment", disk: `"mounts": [{"path": "/home/../var"}]`, wantErr: "canonical path"},
		{name: "duplicate path", disk: `"mounts": [{"path": "/home"},{"path": "/home"}]`, wantErr: "duplicates"},
		{name: "check interval too short", disk: `"check_interval": "30s", "mounts": [{"path": "/"}]`, wantErr: "must be between 1m0s and 24h0m0s"},
		{name: "check interval too long", disk: `"check_interval": "25h", "mounts": [{"path": "/"}]`, wantErr: "must be between 1m0s and 24h0m0s"},
		{name: "bad check interval", disk: `"check_interval": "soon", "mounts": [{"path": "/"}]`, wantErr: "disk.check_interval"},
		{name: "negative cooldown", disk: `"cooldown": "-1m", "mounts": [{"path": "/"}]`, wantErr: "must be between 0s and 168h0m0s"},
		{name: "disk cooldown above limit", disk: `"cooldown": "169h", "mounts": [{"path": "/"}]`, wantErr: "must be between 0s and 168h0m0s"},
		{name: "bad cooldown", disk: `"cooldown": "soon", "mounts": [{"path": "/"}]`, wantErr: "disk.cooldown:"},
		{name: "escalation step too low", disk: `"escalation_step_pct": 0, "mounts": [{"path": "/"}]`, wantErr: "escalation_step_pct must be between"},
		{name: "escalation step too high", disk: `"escalation_step_pct": 51, "mounts": [{"path": "/"}]`, wantErr: "escalation_step_pct must be between"},
		{name: "unknown disk field", disk: `"extra": 1, "mounts": [{"path": "/"}]`, wantErr: `unknown field "extra"`},
		{name: "unknown read-only field", disk: `"read_only": {"interval": 1}, "mounts": [{"path": "/"}]`, wantErr: `unknown field "interval"`},
		{name: "read-only interval too short", disk: `"read_only": {"check_interval": "5s"}, "mounts": [{"path": "/"}]`, wantErr: "read_only.check_interval must be between 10s and 1h0m0s"},
		{name: "read-only interval too long", disk: `"read_only": {"check_interval": "2h"}, "mounts": [{"path": "/"}]`, wantErr: "read_only.check_interval must be between 10s and 1h0m0s"},
		{name: "bad read-only interval", disk: `"read_only": {"check_interval": "soon"}, "mounts": [{"path": "/"}]`, wantErr: "disk.read_only.check_interval:"},
		{name: "read-only switch is not a boolean", disk: `"read_only": {"enabled": "yes"}, "mounts": [{"path": "/"}]`, wantErr: "disk.read_only.enabled"},
		{name: "mount read-only flag is not a boolean", disk: `"mounts": [{"path": "/", "read_only": "yes"}]`, wantErr: "read_only"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, `"disk": {`+tc.disk+`}, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	badThresholds := []struct {
		name string
		val  string
	}{
		{name: "zero", val: "0"},
		{name: "negative", val: "-5"},
		{name: "hundred", val: "100"},
	}
	for _, field := range []string{"threshold_pct", "inode_threshold_pct"} {
		for _, tc := range badThresholds {
			t.Run(field+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				doc := mutateConfig(t, `"load": {`, `"disk": {"mounts": [{"path": "/", "`+field+`": `+tc.val+`}]}, "load": {`)
				_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
				if err == nil || !strings.Contains(err.Error(), field+" must be between 1 and 99 or omitted") {
					t.Fatalf("expected %s range error, got %v", field, err)
				}
			})
		}
	}
	nonPrintable := []struct {
		name string
		path string
	}{
		{name: "control character", path: `/home\n`},
		{name: "c1 control character", path: `/home\u0085`},
		{name: "bidi override", path: `/home\u202e`},
	}
	for _, tc := range nonPrintable {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, `"disk": {"mounts": [{"path": "`+tc.path+`"}]}, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), "non-printable characters") {
				t.Fatalf("expected non-printable path error, got %v", err)
			}
		})
	}
	if _, err := validateMountPath("/mnt/\xff"); err == nil || !strings.Contains(err.Error(), "must be valid UTF-8") {
		t.Fatalf("expected invalid UTF-8 error for mount path, got %v", err)
	}
}
