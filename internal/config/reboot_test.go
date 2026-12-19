package config

import (
	"strings"
	"testing"
)

func TestBuildRebootDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg := buildReboot(nil)
	if !cfg.Enabled {
		t.Fatalf("expected an enabled monitor without a reboot block, got %+v", cfg)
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
		{name: "empty block keeps the default", want: RebootConfig{Enabled: true}},
		{name: "explicitly enabled", raw: fileReboot{Enabled: &enabled}, want: RebootConfig{Enabled: true}},
		{name: "explicitly disabled", raw: fileReboot{Enabled: &disabled}, want: RebootConfig{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := buildReboot(&tc.raw); got != tc.want {
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestLoadFileParsesRebootConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"reboot": {"enabled": false}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Reboot.Enabled {
		t.Fatalf("expected a disabled monitor, got %+v", cfg.Reboot)
	}
}

func TestLoadFileDefaultsRebootConfig(t *testing.T) {
	t.Parallel()

	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Reboot.Enabled {
		t.Fatalf("expected an enabled monitor without a reboot block, got %+v", cfg.Reboot)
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
