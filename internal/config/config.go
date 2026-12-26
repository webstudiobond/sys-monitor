// Package config loads the sys-monitor configuration and refuses settings stored outside a root-private directory.
package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultCheckInterval = 25 * time.Second
	minCheckInterval     = 5 * time.Second
	maxCheckInterval     = time.Hour
	defaultLoadCooldown  = time.Minute
	maxLoadCooldown      = 24 * time.Hour
	maxAuditRepeatWindow = 24 * time.Hour
	defaultConfigDir     = "/etc/sys-monitor"
	defaultConfigFile    = "config.json"
	credentialEnvVar     = "CREDENTIALS_DIRECTORY"
	credentialRootPrefix = "/run/credentials"
	credentialConfigFile = "config"
)

// Supported notification channel types accepted in configuration.
const (
	ChannelTypeTelegram = "telegram"
	ChannelTypeMatrix   = "matrix"
	ChannelTypeNtfy     = "ntfy"
)

var (
	configDir          = defaultConfigDir
	credentialRoot     = credentialRootPrefix
	currentEffectiveID = os.Geteuid
)

// Config holds the validated runtime settings of the daemon.
type Config struct {
	Routing    RoutingConfig
	ServerName string
	Channels   []ChannelConfig
	Audit      AuditConfig
	Units      UnitsConfig
	Disk       DiskConfig
	Load       LoadConfig
	OOM        OOMConfig
	Reboot     RebootConfig
	Storage    StorageConfig
	NTP        NTPConfig
}

// UnitRestartsConfig keeps the settings for detecting repeated systemd unit restarts (crash-loops)
// via NRestarts within a sliding window.
type UnitRestartsConfig struct {
	Enabled   bool
	Threshold int
	Window    time.Duration
	Cooldown  time.Duration
}

// UnitsConfig keeps the settings of watched systemd unit failure and restart-loop monitoring.
type UnitsConfig struct {
	Watch         []string
	CheckInterval time.Duration
	Restarts      UnitRestartsConfig
}

// DiskConfig keeps the settings of filesystem usage display, low-space alerting, and read-only
// remount detection.
type DiskConfig struct {
	Mounts            []DiskMountConfig
	CheckInterval     time.Duration
	Cooldown          time.Duration
	EscalationStepPct int
	ReadOnly          ReadOnlyConfig
}

// ReadOnlyConfig keeps the settings of the read-only remount monitor. CheckInterval is how often
// the superblock of every watched mount is inspected.
type ReadOnlyConfig struct {
	Enabled       bool
	CheckInterval time.Duration
}

// DiskMountConfig defines one monitored filesystem mountpoint and its optional alert thresholds for
// used space and used inodes. ReadOnly marks a filesystem that is read-only by design, so its state
// is neither watched nor reported.
type DiskMountConfig struct {
	Path              string
	ThresholdPct      int
	InodeThresholdPct int
	ReadOnly          bool
}

// AlertsEnabled reports whether the mount alerts on used space, used inodes, or both; otherwise it
// only appears in the load report.
func (m DiskMountConfig) AlertsEnabled() bool {
	return m.ThresholdPct > 0 || m.InodeThresholdPct > 0
}

// LoadConfig keeps the settings of the high load monitor.
type LoadConfig struct {
	CheckInterval time.Duration
	Cooldown      time.Duration
	Threshold     float64
}

// AuditConfig keeps the settings of the SSH login monitor.
type AuditConfig struct {
	Whitelist    []WhitelistRule
	RepeatWindow time.Duration
}

// OOMConfig keeps the settings of the OOM kill monitor. Window is the period in which kills that
// follow a reported one are condensed into one summary; zero reports every kill on its own.
type OOMConfig struct {
	Enabled bool
	Window  time.Duration
}

// RebootRequiredConfig keeps the settings of pending reboot alerts triggered by /run/reboot-required
// or an installed kernel newer than the running one. Grace delays the first alert while updates
// finish; Cooldown sets the interval between reminders, or zero to alert once per boot.
type RebootRequiredConfig struct {
	Enabled       bool
	CheckInterval time.Duration
	Grace         time.Duration
	Cooldown      time.Duration
}

// RebootConfig keeps the settings of the host reboot monitor and pending reboot reminders.
type RebootConfig struct {
	Required RebootRequiredConfig
	Enabled  bool
}

// StorageConfig keeps the settings of the storage error monitor. Burst is how long errors that
// follow the first one are collected before they are reported together; zero reports the first
// error at once. Cooldown is how long one device and error class then holds back the next report.
type StorageConfig struct {
	Enabled  bool
	Burst    time.Duration
	Cooldown time.Duration
}

// NTPConfig keeps the settings of the clock synchronization monitor, which stays off until its
// block appears in the configuration. Grace is how long the clock must stay unsynchronized before
// the first alert. Cooldown is how long one alert holds back the next one, doubling after every
// alert up to a day; zero reports an episode once.
type NTPConfig struct {
	Enabled       bool
	CheckInterval time.Duration
	Grace         time.Duration
	Cooldown      time.Duration
}

// ChannelConfig describes one named notification destination.
type ChannelConfig struct {
	Telegram TelegramConfig
	Matrix   MatrixConfig
	Name     string
	Type     string
	Ntfy     NtfyConfig
}

// TelegramConfig holds the Telegram Bot API credentials.
type TelegramConfig struct {
	BotToken string
	ChatID   string
}

// MatrixConfig holds the homeserver coordinates.
type MatrixConfig struct {
	URL               string
	RoomID            string
	AccessToken       string
	AllowInsecureHTTP bool
}

// NtfyConfig holds the topic coordinates.
type NtfyConfig struct {
	URL               string
	Topic             string
	Token             string
	AllowInsecureHTTP bool
}

// RoutingConfig defines optional per-category delivery, escalation, and fallback rules.
type RoutingConfig struct {
	Default     *RouteRule
	Audit       *RouteRule
	Load        *RouteRule
	Disk        *RouteRule
	Units       *RouteRule
	OOM         *RouteRule
	Reboot      *RouteRule
	Storage     *RouteRule
	NTP         *RouteRule
	Healthcheck *RouteRule
}

// RouteRule defines primary, escalated, and fallback channel names for one alert category.
type RouteRule struct {
	Escalate *EscalationRule
	Channels []string
	Fallback []string
}

// EscalationRule adds channels when a category fires repeatedly within a time window.
type EscalationRule struct {
	Channels []string
	Window   time.Duration
	After    int
}

// Load reads and validates the configuration from systemd credentials when running unprivileged or from the default directory.
func Load(ctx context.Context) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context canceled before loading config: %w", err)
	}
	if currentEffectiveID() != 0 {
		if credDir := os.Getenv(credentialEnvVar); credDir != "" {
			return loadCredentialFromDir(credDir)
		}
	}
	return loadFromDir(ctx, configDir)
}

func hasParentSegment(rawPath string) bool {
	for segment := range strings.SplitSeq(rawPath, string(filepath.Separator)) {
		if segment == ".." {
			return true
		}
	}
	return false
}

func loadCredentialFromDir(rawDir string) (*Config, error) {
	if rawDir == "" || strings.ContainsRune(rawDir, 0) || !filepath.IsAbs(rawDir) || hasParentSegment(rawDir) {
		return nil, fmt.Errorf("credential directory %q is invalid", rawDir)
	}
	root := filepath.Clean(credentialRoot)
	cleanDir := filepath.Clean(rawDir)
	rel, err := filepath.Rel(root, cleanDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "..") || strings.ContainsRune(rel, filepath.Separator) {
		return nil, fmt.Errorf("credential directory %q must be directly under %q", cleanDir, root)
	}
	return loadFileFromDirWithPolicy(cleanDir, credentialConfigFile, credentialTrustPolicy)
}

func loadFromDir(ctx context.Context, baseDir string) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context canceled before loading config: %w", err)
	}
	return loadFileFromDir(baseDir, defaultConfigFile)
}
