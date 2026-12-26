package config

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultRequiredOwnerIsRoot(t *testing.T) {
	t.Parallel()

	owner := defaultRequiredOwner()
	if owner.uid != 0 || owner.gid != 0 {
		t.Fatalf("expected root ownership requirement, got %+v", owner)
	}
}

func TestLoadFromDirReturnsValidatedConfig(t *testing.T) {
	t.Parallel()

	dir := writeTrustedConfig(t, baseConfig)

	cfg, err := loadFromDir(context.Background(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertBaseConfigLoaded(t, cfg)
}

func assertBaseConfigLoaded(t *testing.T, cfg *Config) {
	t.Helper()

	if cfg.ServerName != "srv-example-01" || len(cfg.Channels) != 3 {
		t.Fatalf("unexpected base config loaded: %+v", cfg)
	}
	assertLoadSettings(t, cfg)
	assertChannelSettings(t, cfg)
}

func TestLoadFromDirRejectsUntrustedDirectory(t *testing.T) {
	t.Parallel()

	dir := writeTrustedConfig(t, baseConfig)
	chmodConfigEntry(t, dir, 0o755)

	_, err := loadFromDir(context.Background(), dir)
	assertTrustedPathError(t, err, dir, "0755")
}

func TestLoadFromDirCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := loadFromDir(ctx, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "context canceled before loading config") {
		t.Fatalf("expected canceled context error, got %v", err)
	}
}

func TestLoadCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Load(ctx)
	if err == nil || !strings.Contains(err.Error(), "context canceled before loading config") {
		t.Fatalf("expected canceled context error, got %v", err)
	}
}

func TestLoadUsesDefaultDirectory(t *testing.T) {
	t.Setenv(credentialEnvVar, "")
	dir := writeTrustedConfig(t, baseConfig)
	original := configDir
	configDir = dir
	t.Cleanup(func() { configDir = original })

	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertBaseConfigLoaded(t, cfg)
}

func nonRootEffectiveID() int {
	return 998
}

func rootEffectiveID() int {
	return 0
}

func writeCredentialFixture(t *testing.T, rootDir, unit string, dirMode, fileMode fs.FileMode) string {
	t.Helper()

	unitDir := filepath.Join(rootDir, unit)
	if err := os.MkdirAll(unitDir, 0o700); err != nil {
		t.Fatalf("create credential dir %q: %v", unitDir, err)
	}
	credFile := filepath.Join(unitDir, credentialConfigFile)
	if err := os.WriteFile(credFile, []byte(baseConfig), 0o600); err != nil {
		t.Fatalf("write credential file %q: %v", credFile, err)
	}
	chmodConfigEntry(t, credFile, fileMode)
	chmodConfigEntry(t, unitDir, dirMode)
	t.Cleanup(func() {
		chmodConfigEntry(t, unitDir, 0o700)
	})
	return unitDir
}

func TestLoadUsesSystemdCredentialWhenNonRoot(t *testing.T) {
	cases := []struct {
		name     string
		unit     string
		dirMode  fs.FileMode
		fileMode fs.FileMode
	}{
		{name: "group readable systemd credential", unit: "sys-monitor.service", dirMode: 0o550, fileMode: 0o440},
		{name: "owner only systemd credential", unit: "sys-monitor-health.service", dirMode: 0o500, fileMode: 0o400},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := t.TempDir()
			unitDir := writeCredentialFixture(t, rootDir, tc.unit, tc.dirMode, tc.fileMode)

			origCredRoot, origUID := credentialRoot, currentEffectiveID
			credentialRoot = rootDir
			currentEffectiveID = nonRootEffectiveID
			t.Cleanup(func() {
				credentialRoot = origCredRoot
				currentEffectiveID = origUID
			})
			t.Setenv(credentialEnvVar, unitDir)

			cfg, err := Load(context.Background())
			if err != nil {
				t.Fatalf("expected credential config load to succeed, got %v", err)
			}
			assertBaseConfigLoaded(t, cfg)
		})
	}
}

func TestLoadRejectsUntrustedCredentialDirectory(t *testing.T) {
	origCredRoot, origUID := credentialRoot, currentEffectiveID
	t.Cleanup(func() {
		credentialRoot = origCredRoot
		currentEffectiveID = origUID
	})
	currentEffectiveID = nonRootEffectiveID

	rootDir := t.TempDir()
	credentialRoot = rootDir

	outsideCases := []struct {
		prepare func(t *testing.T) string
		name    string
	}{
		{
			name:    "outside credential root",
			prepare: func(t *testing.T) string { return t.TempDir() },
		},
		{
			name:    "parent traversal outside credential root",
			prepare: func(*testing.T) string { return filepath.Join(rootDir, "..", "escape") },
		},
		{
			name:    "nested subdirectory under credential root",
			prepare: func(*testing.T) string { return filepath.Join(rootDir, "unit.service", "nested") },
		},
	}

	for _, tc := range outsideCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(credentialEnvVar, tc.prepare(t))
			_, err := Load(context.Background())
			if err == nil || !strings.Contains(err.Error(), "must be directly under") {
				t.Fatalf("expected containment error, got %v", err)
			}
		})
	}

	cases := []struct {
		prepare func(t *testing.T) string
		name    string
		wantErr string
	}{
		{
			name:    "relative credential directory",
			prepare: func(*testing.T) string { return "relative/cred" },
			wantErr: "is invalid",
		},
		{
			name:    "uncleaned dotdot segment in credential directory",
			prepare: func(*testing.T) string { return rootDir + "/unit.service/sub/.." },
			wantErr: "is invalid",
		},
		{
			name: "writable credential directory",
			prepare: func(t *testing.T) string {
				return writeCredentialFixture(t, rootDir, "writable-dir.service", 0o750, 0o440)
			},
			wantErr: "expected 0500 or 0550",
		},
		{
			name: "world readable credential directory",
			prepare: func(t *testing.T) string {
				return writeCredentialFixture(t, rootDir, "world-dir.service", 0o555, 0o440)
			},
			wantErr: "expected 0500 or 0550",
		},
		{
			name: "writable credential file",
			prepare: func(t *testing.T) string {
				return writeCredentialFixture(t, rootDir, "writable-file.service", 0o550, 0o640)
			},
			wantErr: "expected 0400 or 0440",
		},
		{
			name: "world readable credential file",
			prepare: func(t *testing.T) string {
				return writeCredentialFixture(t, rootDir, "world-file.service", 0o550, 0o444)
			},
			wantErr: "expected 0400 or 0440",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(credentialEnvVar, tc.prepare(t))
			_, err := Load(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadIgnoresCredentialDirectoryWhenRoot(t *testing.T) {
	defaultDir := writeTrustedConfig(t, baseConfig)
	origConfigDir, origUID := configDir, currentEffectiveID
	configDir = defaultDir
	currentEffectiveID = rootEffectiveID
	t.Cleanup(func() {
		configDir = origConfigDir
		currentEffectiveID = origUID
	})
	t.Setenv(credentialEnvVar, "/nonexistent/outside/root")

	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatalf("expected root Load to ignore CREDENTIALS_DIRECTORY and read default configDir, got %v", err)
	}
	assertBaseConfigLoaded(t, cfg)
}
