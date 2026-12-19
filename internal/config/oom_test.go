package config

import (
	"strings"
	"testing"
	"time"
)

func TestBuildOOMDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildOOM(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Enabled || cfg.Window != defaultOOMWindow {
		t.Fatalf("expected an enabled monitor with window %s, got %+v", defaultOOMWindow, cfg)
	}
}

func TestBuildOOMAcceptsExplicitValues(t *testing.T) {
	t.Parallel()

	disabled := false
	enabled := true
	tests := []struct {
		name string
		raw  fileOOM
		want OOMConfig
	}{
		{name: "empty block keeps defaults", want: OOMConfig{Enabled: true, Window: 15 * time.Minute}},
		{name: "explicitly enabled", raw: fileOOM{Enabled: &enabled}, want: OOMConfig{Enabled: true, Window: 15 * time.Minute}},
		{name: "disabled keeps the window", raw: fileOOM{Enabled: &disabled, Window: "30m"}, want: OOMConfig{Window: 30 * time.Minute}},
		{name: "shortest window", raw: fileOOM{Window: "1m"}, want: OOMConfig{Enabled: true, Window: time.Minute}},
		{name: "longest window", raw: fileOOM{Window: "1h"}, want: OOMConfig{Enabled: true, Window: time.Hour}},
		{name: "condensation disabled", raw: fileOOM{Window: "0s"}, want: OOMConfig{Enabled: true}},
		{name: "sub-minute zero window", raw: fileOOM{Window: "0ms"}, want: OOMConfig{Enabled: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildOOM(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestBuildOOMRejectsInvalidWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		window  string
		wantErr string
	}{
		{name: "not a duration", window: "later", wantErr: "oom.window:"},
		{name: "negative", window: "-5m", wantErr: "oom.window must not be negative"},
		{name: "too short", window: "30s", wantErr: "oom.window must be between 1m0s and 1h0m0s"},
		{name: "too long", window: "90m", wantErr: "oom.window must be between 1m0s and 1h0m0s"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := buildOOM(&fileOOM{Window: tc.window})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadFileParsesOOMConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"oom": {"enabled": false, "window": "45m"}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.OOM.Enabled || cfg.OOM.Window != 45*time.Minute {
		t.Fatalf("expected a disabled monitor with window 45m, got %+v", cfg.OOM)
	}
}

func TestLoadFileDefaultsOOMConfig(t *testing.T) {
	t.Parallel()

	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.OOM.Enabled || cfg.OOM.Window != defaultOOMWindow {
		t.Fatalf("expected an enabled monitor with window %s, got %+v", defaultOOMWindow, cfg.OOM)
	}
}

func TestLoadFileRejectsInvalidOOMConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		oom     string
		wantErr string
	}{
		{name: "enabled as string", oom: `"oom": {"enabled": "yes"}`, wantErr: "fileConfig.oom.enabled"},
		{name: "enabled as number", oom: `"oom": {"enabled": 1}`, wantErr: "fileConfig.oom.enabled"},
		{name: "window as number", oom: `"oom": {"window": 900}`, wantErr: "fileConfig.oom.window"},
		{name: "window as array", oom: `"oom": {"window": ["15m"]}`, wantErr: "fileConfig.oom.window"},
		{name: "unknown field", oom: `"oom": {"cooldown": "5m"}`, wantErr: `unknown field "cooldown"`},
		{name: "window out of range", oom: `"oom": {"window": "30s"}`, wantErr: "oom.window must be between"},
		{name: "block as array", oom: `"oom": []`, wantErr: "fileConfig.oom"},
		{name: "block as string", oom: `"oom": "on"`, wantErr: "fileConfig.oom"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, tc.oom+`, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
