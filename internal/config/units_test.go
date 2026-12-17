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
		{name: "check interval too short", units: `"check_interval": "10s", "watch": ["svc-five.service"]`, wantErr: "at least 15s"},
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
