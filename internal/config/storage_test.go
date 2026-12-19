package config

import (
	"strings"
	"testing"
	"time"
)

func TestBuildStorageDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()

	cfg, err := buildStorage(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Enabled || cfg.Burst != defaultStorageBurst || cfg.Cooldown != defaultStorageCooldown {
		t.Fatalf("expected an enabled monitor with burst %s and cooldown %s, got %+v", defaultStorageBurst, defaultStorageCooldown, cfg)
	}
}

func TestBuildStorageAcceptsExplicitValues(t *testing.T) {
	t.Parallel()

	disabled := false
	enabled := true
	tests := []struct {
		name string
		raw  fileStorage
		want StorageConfig
	}{
		{name: "empty block keeps defaults", want: StorageConfig{Enabled: true, Burst: defaultStorageBurst, Cooldown: defaultStorageCooldown}},
		{name: "switch left on", raw: fileStorage{Enabled: &enabled}, want: StorageConfig{Enabled: true, Burst: defaultStorageBurst, Cooldown: defaultStorageCooldown}},
		{
			name: "switched off keeps the timings",
			raw:  fileStorage{Enabled: &disabled, Burst: "1s", Cooldown: "30m"},
			want: StorageConfig{Burst: time.Second, Cooldown: 30 * time.Minute},
		},
		{name: "shortest burst", raw: fileStorage{Burst: "1s"}, want: StorageConfig{Enabled: true, Burst: time.Second, Cooldown: defaultStorageCooldown}},
		{name: "longest burst", raw: fileStorage{Burst: "5m"}, want: StorageConfig{Enabled: true, Burst: 5 * time.Minute, Cooldown: defaultStorageCooldown}},
		{name: "burst switched off", raw: fileStorage{Burst: "0s"}, want: StorageConfig{Enabled: true, Cooldown: defaultStorageCooldown}},
		{name: "sub-second zero burst", raw: fileStorage{Burst: "0ms"}, want: StorageConfig{Enabled: true, Cooldown: defaultStorageCooldown}},
		{
			name: "shortest cooldown",
			raw:  fileStorage{Cooldown: "1m"},
			want: StorageConfig{Enabled: true, Burst: defaultStorageBurst, Cooldown: time.Minute},
		},
		{
			name: "longest cooldown",
			raw:  fileStorage{Cooldown: "24h"},
			want: StorageConfig{Enabled: true, Burst: defaultStorageBurst, Cooldown: 24 * time.Hour},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildStorage(&tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("expected %+v, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestBuildStorageRejectsBurstsOutsideTheRange(t *testing.T) {
	t.Parallel()

	for _, burst := range []string{"999ms", "6m"} {
		t.Run(burst, func(t *testing.T) {
			t.Parallel()

			_, err := buildStorage(&fileStorage{Burst: burst})
			if err == nil || err.Error() != "storage.burst must be between 1s and 5m0s, or 0s to report the first error at once" {
				t.Fatalf("expected the burst to be out of range, got %v", err)
			}
		})
	}
}

func TestBuildStorageRejectsCooldownsOutsideTheRange(t *testing.T) {
	t.Parallel()

	for _, cooldown := range []string{"-5m", "0s", "30s", "25h"} {
		t.Run(cooldown, func(t *testing.T) {
			t.Parallel()

			_, err := buildStorage(&fileStorage{Cooldown: cooldown})
			if err == nil || err.Error() != "storage.cooldown must be between 1m0s and 24h0m0s" {
				t.Fatalf("expected the cooldown to be out of range, got %v", err)
			}
		})
	}
}

func TestBuildStorageRejectsUnparsableTimings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     fileStorage
		wantErr string
	}{
		{name: "burst is not a duration", raw: fileStorage{Burst: "whenever"}, wantErr: "storage.burst:"},
		{name: "cooldown is not a duration", raw: fileStorage{Cooldown: "someday"}, wantErr: "storage.cooldown:"},
		{name: "negative burst", raw: fileStorage{Burst: "-5s"}, wantErr: "storage.burst must not be negative"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := buildStorage(&tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadFileParsesStorageConfig(t *testing.T) {
	t.Parallel()

	doc := mutateConfig(t, `"load": {`, `"storage": {"enabled": false, "burst": "1s", "cooldown": "2h"}, "load": {`)
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Storage.Enabled || cfg.Storage.Burst != time.Second || cfg.Storage.Cooldown != 2*time.Hour {
		t.Fatalf("expected a disabled monitor with burst 1s and cooldown 2h, got %+v", cfg.Storage)
	}
}

func TestLoadFileDefaultsStorageConfig(t *testing.T) {
	t.Parallel()

	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.Storage.Enabled || cfg.Storage.Burst != defaultStorageBurst || cfg.Storage.Cooldown != defaultStorageCooldown {
		t.Fatalf("expected an enabled monitor without a storage block, got %+v", cfg.Storage)
	}
}

func TestLoadFileRejectsInvalidStorageConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		storage string
		wantErr string
	}{
		{name: "switch as string", storage: `"storage": {"enabled": "yes"}`, wantErr: "fileConfig.storage.enabled"},
		{name: "switch as number", storage: `"storage": {"enabled": 1}`, wantErr: "fileConfig.storage.enabled"},
		{name: "burst as number", storage: `"storage": {"burst": 30}`, wantErr: "fileConfig.storage.burst"},
		{name: "cooldown as array", storage: `"storage": {"cooldown": ["1h"]}`, wantErr: "fileConfig.storage.cooldown"},
		{name: "unknown storage field", storage: `"storage": {"window": "5m"}`, wantErr: `unknown field "window"`},
		{name: "burst above the range", storage: `"storage": {"burst": "10m"}`, wantErr: "storage.burst must be between"},
		{name: "cooldown below the range", storage: `"storage": {"cooldown": "0s"}`, wantErr: "storage.cooldown must be between"},
		{name: "storage block as array", storage: `"storage": []`, wantErr: "fileConfig.storage"},
		{name: "storage block as string", storage: `"storage": "on"`, wantErr: "fileConfig.storage"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := mutateConfig(t, `"load": {`, tc.storage+`, "load": {`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
