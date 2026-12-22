package config

import (
	"strings"
	"testing"
	"time"
)

func TestBuildRebootDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildReboot(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := RebootConfig{Enabled: true, Required: defaultRebootRequired()}
	if cfg != want {
		t.Fatalf("expected %+v, got %+v", want, cfg)
	}
}

func TestBuildRebootHonoursTheSwitch(t *testing.T) {
	t.Parallel()

	disabled := false
	enabled := true
	tests := []struct {
		raw  fileReboot
		name string
		want RebootConfig
	}{
		{name: "empty block keeps the default", want: RebootConfig{Enabled: true, Required: defaultRebootRequired()}},
		{name: "explicitly enabled", raw: fileReboot{Enabled: &enabled}, want: RebootConfig{Enabled: true, Required: defaultRebootRequired()}},
		{name: "explicitly disabled", raw: fileReboot{Enabled: &disabled}, want: RebootConfig{Required: defaultRebootRequired()}},
		{
			name: "required explicitly disabled",
			raw:  fileReboot{Enabled: &enabled, Required: &fileRebootRequired{Enabled: &disabled}},
			want: RebootConfig{Enabled: true, Required: RebootRequiredConfig{CheckInterval: 15 * time.Minute, Grace: time.Hour, Cooldown: 24 * time.Hour}},
		},
		{
			name: "required custom timings",
			raw:  fileReboot{Required: &fileRebootRequired{CheckInterval: "45m", Grace: "0s", Cooldown: "72h"}},
			want: RebootConfig{Enabled: true, Required: RebootRequiredConfig{Enabled: true, CheckInterval: 45 * time.Minute, Cooldown: 72 * time.Hour}},
		},
		{
			name: "required once per boot",
			raw:  fileReboot{Required: &fileRebootRequired{CheckInterval: "1m", Grace: "18h", Cooldown: "0s"}},
			want: RebootConfig{Enabled: true, Required: RebootRequiredConfig{Enabled: true, CheckInterval: time.Minute, Grace: 18 * time.Hour}},
		},
		{
			name: "required maximum cooldown",
			raw:  fileReboot{Required: &fileRebootRequired{CheckInterval: "20h", Cooldown: "168h"}},
			want: RebootConfig{Enabled: true, Required: RebootRequiredConfig{Enabled: true, CheckInterval: 20 * time.Hour, Grace: time.Hour, Cooldown: 168 * time.Hour}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildReboot(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestLoadFileParsesRebootConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"reboot": {"enabled": false, "required": {"enabled": true, "check_interval": "10m", "grace": "2h", "cooldown": "48h"}}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := RebootConfig{
		Enabled: false,
		Required: RebootRequiredConfig{
			Enabled:       true,
			CheckInterval: 10 * time.Minute,
			Grace:         2 * time.Hour,
			Cooldown:      48 * time.Hour,
		},
	}
	if cfg.Reboot != want {
		t.Fatalf("expected %+v, got %+v", want, cfg.Reboot)
	}
}

func TestLoadFileDefaultsRebootConfig(t *testing.T) {
	t.Parallel()

	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := RebootConfig{Enabled: true, Required: defaultRebootRequired()}
	if cfg.Reboot != want {
		t.Fatalf("expected %+v, got %+v", want, cfg.Reboot)
	}
}

func TestLoadFileRejectsInvalidRebootConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		reboot  string
		wantErr string
	}{
		{name: "enabled as string", reboot: `"reboot": {"enabled": "yes"}`, wantErr: "fileConfig.reboot.enabled"},
		{name: "enabled as number", reboot: `"reboot": {"enabled": 1}`, wantErr: "fileConfig.reboot.enabled"},
		{name: "unknown field", reboot: `"reboot": {"cooldown": "5m"}`, wantErr: `unknown field "cooldown"`},
		{name: "block as array", reboot: `"reboot": []`, wantErr: "fileConfig.reboot"},
		{name: "block as string", reboot: `"reboot": "on"`, wantErr: "fileConfig.reboot"},
		{name: "required interval malformed", reboot: `"reboot": {"required": {"check_interval": "fast"}}`, wantErr: "reboot.required.check_interval:"},
		{name: "required interval too short", reboot: `"reboot": {"required": {"check_interval": "30s"}}`, wantErr: "reboot.required.check_interval must be between"},
		{name: "required interval too long", reboot: `"reboot": {"required": {"check_interval": "25h"}}`, wantErr: "reboot.required.check_interval must be between"},
		{name: "required grace malformed", reboot: `"reboot": {"required": {"grace": "later"}}`, wantErr: "reboot.required.grace:"},
		{name: "required grace negative", reboot: `"reboot": {"required": {"grace": "-1m"}}`, wantErr: "reboot.required.grace must be between"},
		{name: "required grace too long", reboot: `"reboot": {"required": {"grace": "25h"}}`, wantErr: "reboot.required.grace must be between"},
		{name: "required cooldown malformed", reboot: `"reboot": {"required": {"cooldown": "daily"}}`, wantErr: "reboot.required.cooldown:"},
		{name: "required cooldown too short", reboot: `"reboot": {"required": {"cooldown": "40m"}}`, wantErr: "reboot.required.cooldown must be between"},
		{name: "required cooldown too long", reboot: `"reboot": {"required": {"cooldown": "169h"}}`, wantErr: "reboot.required.cooldown must be between"},
		{name: "required unknown field", reboot: `"reboot": {"required": {"window": "1h"}}`, wantErr: `unknown field "window"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, tc.reboot+`, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
