package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildUnitsDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildUnits(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Watch) != 0 || cfg.CheckInterval != defaultUnitsCheckInterval {
		t.Fatalf("expected empty watch list with default interval %s, got %+v", defaultUnitsCheckInterval, cfg)
	}
}

func TestLoadFileParsesUnitsConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"units": {
    "check_interval": "30s",
    "watch": ["bro-full.service", "docker.service", "worker@1.service", "backup.timer"]
  },
  "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Units.CheckInterval != 30*time.Second {
		t.Fatalf("expected 30s check interval, got %s", cfg.Units.CheckInterval)
	}
	want := []string{"bro-full.service", "docker.service", "worker@1.service", "backup.timer"}
	if !slices.Equal(cfg.Units.Watch, want) {
		t.Fatalf("expected watched units %q, got %q", want, cfg.Units.Watch)
	}
	if cfg.Units.Restarts != defaultUnitRestarts() {
		t.Fatalf("expected default restart settings %+v, got %+v", defaultUnitRestarts(), cfg.Units.Restarts)
	}
}

func TestBuildUnitRestartsOverridesAndValidation(t *testing.T) {
	t.Parallel()

	disabled := false
	low := 2
	high := 100
	valid := []struct {
		raw  fileUnitRestarts
		name string
		want UnitRestartsConfig
	}{
		{
			name: "explicitly disabled",
			raw:  fileUnitRestarts{Enabled: &disabled},
			want: UnitRestartsConfig{Threshold: 3, Window: 15 * time.Minute, Cooldown: time.Hour},
		},
		{
			name: "minimum bounds",
			raw:  fileUnitRestarts{Threshold: &low, Window: "2m", Cooldown: "6m"},
			want: UnitRestartsConfig{Enabled: true, Threshold: 2, Window: 2 * time.Minute, Cooldown: 6 * time.Minute},
		},
		{
			name: "maximum threshold and custom windows",
			raw:  fileUnitRestarts{Threshold: &high, Window: "22h", Cooldown: "14h"},
			want: UnitRestartsConfig{Enabled: true, Threshold: 100, Window: 22 * time.Hour, Cooldown: 14 * time.Hour},
		},
	}

	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildUnitRestarts(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}

	invalid := []struct {
		name     string
		restarts string
		wantErr  string
	}{
		{name: "threshold too low", restarts: `"threshold": 1`, wantErr: "units.restarts.threshold must be between"},
		{name: "threshold too high", restarts: `"threshold": 101`, wantErr: "units.restarts.threshold must be between"},
		{name: "window malformed", restarts: `"window": "soon"`, wantErr: "units.restarts.window:"},
		{name: "window too short", restarts: `"window": "45s"`, wantErr: "units.restarts.window must be between"},
		{name: "window too long", restarts: `"window": "26h"`, wantErr: "units.restarts.window must be between"},
		{name: "cooldown malformed", restarts: `"cooldown": "later"`, wantErr: "units.restarts.cooldown:"},
		{name: "cooldown too short", restarts: `"cooldown": "4m"`, wantErr: "units.restarts.cooldown must be between"},
		{name: "cooldown too long", restarts: `"cooldown": "27h"`, wantErr: "units.restarts.cooldown must be between"},
		{name: "unknown restart field", restarts: `"burst": "5m"`, wantErr: `unknown field "burst"`},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, `"units": {"watch": ["restarts-svc.service"], "restarts": {`+tc.restarts+`}}, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadFileRejectsInvalidUnitsConfig(t *testing.T) {
	t.Parallel()

	tooMany := make([]string, 0, maxWatchedUnits+1)
	for i := range maxWatchedUnits + 1 {
		tooMany = append(tooMany, fmt.Sprintf(`"unit-%d.service"`, i))
	}

	cases := []struct {
		name    string
		units   string
		wantErr string
	}{
		{name: "empty watch", units: `"watch": []`, wantErr: "must contain at least one unit"},
		{name: "too many units", units: `"watch": [` + strings.Join(tooMany, ",") + `]`, wantErr: "at most 32 units"},
		{name: "duplicate unit", units: `"watch": ["svc-one.service", "svc-one.service"]`, wantErr: "duplicates"},
		{name: "empty unit name", units: `"watch": [""]`, wantErr: "unit name must not be empty"},
		{name: "missing suffix", units: `"watch": ["svc-three"]`, wantErr: "recognized systemd unit suffix"},
		{name: "unsupported suffix", units: `"watch": ["svc-four.conf"]`, wantErr: "recognized systemd unit suffix"},
		{name: "uninstantiated template", units: `"watch": ["bro@.service"]`, wantErr: "uninstantiated template"},
		{name: "double dot", units: `"watch": ["a..b.service"]`, wantErr: "malformed"},
		{name: "oversized name", units: `"watch": ["` + strings.Repeat("a", 260) + `.service"]`, wantErr: "must not exceed 256 characters"},
		{name: "check interval too short", units: `"check_interval": "10s", "watch": ["svc-five.service"]`, wantErr: "units.check_interval must be between 15s and 1h0m0s"},
		{name: "check interval too long", units: `"check_interval": "2h", "watch": ["svc-five.service"]`, wantErr: "units.check_interval must be between 15s and 1h0m0s"},
		{name: "bad check interval", units: `"check_interval": "often", "watch": ["svc-six.service"]`, wantErr: "units.check_interval"},
		{name: "unknown units field", units: `"extra": true, "watch": ["svc-seven.service"]`, wantErr: `unknown field "extra"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, `"units": {`+tc.units+`}, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	badCharacters := []struct {
		name string
		unit string
	}{
		{name: "whitespace", unit: `"svc-two.service "`},
		{name: "wildcard", unit: `"ssh*.service"`},
		{name: "path separator", unit: `"/etc/foo.service"`},
		{name: "leading dash", unit: `"-bad.service"`},
		{name: "control character", unit: `"bad\n.service"`},
	}
	for _, tc := range badCharacters {
		t.Run("bad characters "+tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, `"units": {"watch": [`+tc.unit+`]}, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), "unsupported characters") {
				t.Fatalf("expected unsupported characters error, got %v", err)
			}
		})
	}
}
