package config

import (
	"strings"
	"testing"
	"time"
)

func TestBuildNTPStaysOffWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildNTP(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := NTPConfig{CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown}
	if cfg != want {
		t.Fatalf("expected a disabled monitor with the default timings %+v, got %+v", want, cfg)
	}
}

func TestBuildNTPHonoursTheSwitch(t *testing.T) {
	t.Parallel()

	disabled := false
	enabled := true
	tests := []struct {
		raw  fileNTP
		name string
		want NTPConfig
	}{
		{
			name: "an empty block switches the monitor on",
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown},
		},
		{
			name: "the switch explicitly on",
			raw:  fileNTP{Enabled: &enabled},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown},
		},
		{
			name: "the switch off keeps the timings",
			raw:  fileNTP{Enabled: &disabled, CheckInterval: "20m", Grace: "45m", Cooldown: "0m"},
			want: NTPConfig{CheckInterval: 20 * time.Minute, Grace: 45 * time.Minute},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildNTP(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestBuildNTPAcceptsTheEdgesOfTheRanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw  fileNTP
		name string
		want NTPConfig
	}{
		{
			name: "shortest check interval",
			raw:  fileNTP{CheckInterval: "60s"},
			want: NTPConfig{Enabled: true, CheckInterval: time.Minute, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown},
		},
		{
			name: "longest check interval",
			raw:  fileNTP{CheckInterval: "3600s"},
			want: NTPConfig{Enabled: true, CheckInterval: time.Hour, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown},
		},
		{
			name: "alert as soon as the clock is seen unsynchronized",
			raw:  fileNTP{Grace: "0h"},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Cooldown: defaultNTPCooldown},
		},
		{
			name: "longest grace",
			raw:  fileNTP{Grace: "1440m"},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: 24 * time.Hour, Cooldown: defaultNTPCooldown},
		},
		{
			name: "one alert per episode",
			raw:  fileNTP{Cooldown: "0us"},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace},
		},
		{
			name: "shortest doubling cooldown",
			raw:  fileNTP{Cooldown: "60s"},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: time.Minute},
		},
		{
			name: "longest cooldown",
			raw:  fileNTP{Cooldown: "24h"},
			want: NTPConfig{Enabled: true, CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: 24 * time.Hour},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildNTP(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestBuildNTPRejectsIntervalsAndGracesOutsideTheRanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     fileNTP
		wantErr string
	}{
		{name: "a check interval below the range", raw: fileNTP{CheckInterval: "59s"}, wantErr: "ntp.check_interval must be between 1m0s and 1h0m0s"},
		{name: "a check interval above the range", raw: fileNTP{CheckInterval: "3h"}, wantErr: "ntp.check_interval must be between 1m0s and 1h0m0s"},
		{name: "a malformed check interval", raw: fileNTP{CheckInterval: "hourly"}, wantErr: "ntp.check_interval:"},
		{name: "a negative grace", raw: fileNTP{Grace: "-3m"}, wantErr: "ntp.grace must be between 0s and 24h0m0s"},
		{name: "a grace above the range", raw: fileNTP{Grace: "36h"}, wantErr: "ntp.grace must be between 0s and 24h0m0s"},
		{name: "a malformed grace", raw: fileNTP{Grace: "someday"}, wantErr: "ntp.grace:"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := buildNTP(&tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected an error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestBuildNTPRejectsCooldownsOutsideTheRange(t *testing.T) {
	t.Parallel()

	for _, cooldown := range []string{"-10m", "45s", "30h", "never"} {
		t.Run(cooldown, func(t *testing.T) {
			t.Parallel()

			_, err := buildNTP(&fileNTP{Cooldown: cooldown})
			if err == nil || !strings.HasPrefix(err.Error(), "ntp.cooldown") {
				t.Fatalf("expected the cooldown to be rejected, got %v", err)
			}
		})
	}
}

func TestLoadFileParsesNTPConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"ntp": {"enabled": true, "check_interval": "15m", "grace": "30m", "cooldown": "0s"}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := NTPConfig{Enabled: true, CheckInterval: 15 * time.Minute, Grace: 30 * time.Minute}
	if cfg.NTP != want {
		t.Fatalf("expected %+v, got %+v", want, cfg.NTP)
	}
}

func TestLoadFileLeavesNTPMonitoringOffWithoutTheBlock(t *testing.T) {
	t.Parallel()

	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.NTP.Enabled {
		t.Fatalf("expected the clock monitor to stay off without an ntp block, got %+v", cfg.NTP)
	}
}

func TestLoadFileRejectsInvalidNTPConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ntp     string
		wantErr string
	}{
		{name: "the switch as a string", ntp: `"ntp": {"enabled": "yes"}`, wantErr: "fileConfig.ntp.enabled"},
		{name: "the switch as a number", ntp: `"ntp": {"enabled": 1}`, wantErr: "fileConfig.ntp.enabled"},
		{name: "a misspelled field", ntp: `"ntp": {"interval": "5m"}`, wantErr: `unknown field "interval"`},
		{name: "an array instead of the block", ntp: `"ntp": []`, wantErr: "fileConfig.ntp"},
		{name: "a string instead of the block", ntp: `"ntp": "on"`, wantErr: "fileConfig.ntp"},
		{name: "cooldown out of range", ntp: `"ntp": {"cooldown": "30s"}`, wantErr: "ntp.cooldown must be between 1m0s and 24h0m0s, or 0s to report an unsynchronized clock once"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, tc.ntp+`, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected an error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
