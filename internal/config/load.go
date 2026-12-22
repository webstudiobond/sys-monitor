package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"
)

var errNoChannels = errors.New("at least one channel must be configured under channels")

type fileConfig struct {
	Channels   map[string]json.RawMessage `json:"channels"`
	Routing    *fileRouting               `json:"routing"`
	Disk       *fileDisk                  `json:"disk"`
	Units      *fileUnits                 `json:"units"`
	OOM        *fileOOM                   `json:"oom"`
	Reboot     *fileReboot                `json:"reboot"`
	Storage    *fileStorage               `json:"storage"`
	NTP        *fileNTP                   `json:"ntp"`
	Load       fileLoad                   `json:"load"`
	ServerName string                     `json:"server_name"`
	Audit      fileAudit                  `json:"audit"`
}

type fileLoad struct {
	Threshold     *float64 `json:"threshold"`
	CheckInterval string   `json:"check_interval"`
	Cooldown      string   `json:"cooldown"`
}

type fileAudit struct {
	RepeatWindow string          `json:"repeat_window"`
	Whitelist    []fileWhitelist `json:"whitelist"`
}

type fileWhitelist struct {
	User        string   `json:"user"`
	IP          []string `json:"ip"`
	Fingerprint []string `json:"fingerprint"`
}

func loadFileFromDir(baseDir, name string) (*Config, error) {
	return loadFileFromDirWithPolicy(baseDir, name, defaultTrustPolicy)
}

func loadFileFromDirWithPolicy(baseDir, name string, policy trustPolicy) (*Config, error) {
	fullPath := filepath.Join(filepath.Clean(baseDir), name)
	data, err := readTrustedFileFromDirWithPolicy(baseDir, name, policy)
	if err != nil {
		return nil, fmt.Errorf("load config %q: %w", fullPath, err)
	}

	var raw fileConfig
	if decErr := decodeStrictJSON(data, &raw); decErr != nil {
		return nil, fmt.Errorf("load config %q: %w", fullPath, decErr)
	}

	cfg, err := buildConfig(&raw)
	if err != nil {
		return nil, fmt.Errorf("load config %q: %w", fullPath, err)
	}
	return cfg, nil
}

func decodeStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decErr := decoder.Decode(target); decErr != nil {
		return fmt.Errorf("decode json: %w", decErr)
	}

	var trailing any
	if trailErr := decoder.Decode(&trailing); !errors.Is(trailErr, io.EOF) {
		return errors.New("unexpected trailing data after JSON object")
	}
	return nil
}

func buildConfig(raw *fileConfig) (*Config, error) {
	serverName, err := normalizeServerName(raw.ServerName)
	if err != nil {
		return nil, err
	}

	loadCfg, err := buildLoad(raw.Load)
	if err != nil {
		return nil, err
	}

	auditCfg, err := buildAudit(raw.Audit)
	if err != nil {
		return nil, err
	}

	diskCfg, err := buildDisk(raw.Disk)
	if err != nil {
		return nil, err
	}

	unitsCfg, err := buildUnits(raw.Units)
	if err != nil {
		return nil, err
	}

	oomCfg, err := buildOOM(raw.OOM)
	if err != nil {
		return nil, err
	}

	storageCfg, err := buildStorage(raw.Storage)
	if err != nil {
		return nil, err
	}

	ntpCfg, err := buildNTP(raw.NTP)
	if err != nil {
		return nil, err
	}

	rebootCfg, err := buildReboot(raw.Reboot)
	if err != nil {
		return nil, err
	}

	channels, known, err := buildChannels(raw.Channels)
	if err != nil {
		return nil, err
	}

	routing, err := buildRouting(raw.Routing, known)
	if err != nil {
		return nil, err
	}

	return &Config{
		ServerName: serverName,
		Channels:   channels,
		Audit:      auditCfg,
		Disk:       diskCfg,
		Units:      unitsCfg,
		OOM:        oomCfg,
		Reboot:     rebootCfg,
		Storage:    storageCfg,
		NTP:        ntpCfg,
		Routing:    routing,
		Load:       loadCfg,
	}, nil
}

func buildLoad(raw fileLoad) (LoadConfig, error) {
	if raw.Threshold == nil || *raw.Threshold <= 0 {
		return LoadConfig{}, errors.New("load.threshold must be a positive number")
	}

	interval := defaultCheckInterval
	if raw.CheckInterval != "" {
		parsed, err := time.ParseDuration(raw.CheckInterval)
		if err != nil {
			return LoadConfig{}, fmt.Errorf("load.check_interval: %w", err)
		}
		if parsed < minCheckInterval {
			return LoadConfig{}, fmt.Errorf("load.check_interval must be at least %s", minCheckInterval)
		}
		interval = parsed
	}

	cooldown := defaultLoadCooldown
	if raw.Cooldown != "" {
		parsed, err := time.ParseDuration(raw.Cooldown)
		if err != nil {
			return LoadConfig{}, fmt.Errorf("load.cooldown: %w", err)
		}
		if parsed < 0 {
			return LoadConfig{}, errors.New("load.cooldown must not be negative")
		}
		cooldown = parsed
	}

	return LoadConfig{CheckInterval: interval, Cooldown: cooldown, Threshold: *raw.Threshold}, nil
}

func buildAudit(raw fileAudit) (AuditConfig, error) {
	window := time.Duration(0)
	if raw.RepeatWindow != "" {
		parsed, err := time.ParseDuration(raw.RepeatWindow)
		if err != nil {
			return AuditConfig{}, fmt.Errorf("audit.repeat_window: %w", err)
		}
		if parsed < 0 {
			return AuditConfig{}, errors.New("audit.repeat_window must not be negative")
		}
		window = parsed
	}

	rules, err := buildWhitelistRules(raw.Whitelist)
	if err != nil {
		return AuditConfig{}, err
	}

	return AuditConfig{RepeatWindow: window, Whitelist: rules}, nil
}
