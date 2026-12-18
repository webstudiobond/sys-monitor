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
	}
	if cfg.CheckInterval != want.CheckInterval || cfg.Cooldown != want.Cooldown ||
		cfg.EscalationStepPct != want.EscalationStepPct || !slices.Equal(cfg.Mounts, want.Mounts) {
		t.Fatalf("expected default disk config %+v, got %+v", want, cfg)
	}
}

func TestLoadFileParsesDiskConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"disk": {
    "check_interval": "2m",
    "cooldown": "0s",
    "escalation_step_pct": 10,
    "mounts": [
      {"path": "/", "threshold_pct": 85, "inode_threshold_pct": 90},
      {"path": "/home"},
      {"path": "/srv/data", "threshold_pct": null, "inode_threshold_pct": null},
      {"path": "/srv/mail", "inode_threshold_pct": 95}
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
	wantMounts := []DiskMountConfig{
		{Path: "/", ThresholdPct: 85, InodeThresholdPct: 90},
		{Path: "/home"},
		{Path: "/srv/data"},
		{Path: "/srv/mail", InodeThresholdPct: 95},
	}
	if !slices.Equal(cfg.Disk.Mounts, wantMounts) {
		t.Fatalf("expected mounts %+v, got %+v", wantMounts, cfg.Disk.Mounts)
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
		{name: "control character", disk: `"mounts": [{"path": "/home\n"}]`, wantErr: "control characters"},
		{name: "duplicate path", disk: `"mounts": [{"path": "/home"},{"path": "/home"}]`, wantErr: "duplicates"},
		{name: "check interval too short", disk: `"check_interval": "30s", "mounts": [{"path": "/"}]`, wantErr: "at least 1m0s"},
		{name: "bad check interval", disk: `"check_interval": "soon", "mounts": [{"path": "/"}]`, wantErr: "disk.check_interval"},
		{name: "negative cooldown", disk: `"cooldown": "-1m", "mounts": [{"path": "/"}]`, wantErr: "must not be negative"},
		{name: "bad cooldown", disk: `"cooldown": "soon", "mounts": [{"path": "/"}]`, wantErr: "disk.cooldown:"},
		{name: "escalation step too low", disk: `"escalation_step_pct": 0, "mounts": [{"path": "/"}]`, wantErr: "escalation_step_pct must be between"},
		{name: "escalation step too high", disk: `"escalation_step_pct": 51, "mounts": [{"path": "/"}]`, wantErr: "escalation_step_pct must be between"},
		{name: "unknown disk field", disk: `"extra": 1, "mounts": [{"path": "/"}]`, wantErr: `unknown field "extra"`},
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
}
