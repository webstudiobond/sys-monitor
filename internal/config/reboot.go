package config

import (
	"fmt"
	"time"
)

const (
	defaultRebootRequiredInterval = 15 * time.Minute
	minRebootRequiredInterval     = time.Minute
	maxRebootRequiredInterval     = 24 * time.Hour
	defaultRebootRequiredGrace    = time.Hour
	maxRebootRequiredGrace        = 24 * time.Hour
	defaultRebootRequiredCooldown = 24 * time.Hour
	minRebootRequiredCooldown     = time.Hour
	maxRebootRequiredCooldown     = 7 * 24 * time.Hour
)

type fileReboot struct {
	Enabled  *bool               `json:"enabled"`
	Required *fileRebootRequired `json:"required"`
}

type fileRebootRequired struct {
	Enabled       *bool  `json:"enabled"`
	CheckInterval string `json:"check_interval"`
	Grace         string `json:"grace"`
	Cooldown      string `json:"cooldown"`
}

func defaultRebootRequired() RebootRequiredConfig {
	return RebootRequiredConfig{
		Enabled:       true,
		CheckInterval: defaultRebootRequiredInterval,
		Grace:         defaultRebootRequiredGrace,
		Cooldown:      defaultRebootRequiredCooldown,
	}
}

func buildReboot(raw *fileReboot) (RebootConfig, error) {
	if raw == nil {
		return RebootConfig{Enabled: true, Required: defaultRebootRequired()}, nil
	}
	required, err := buildRebootRequired(raw.Required)
	if err != nil {
		return RebootConfig{}, err
	}
	return RebootConfig{
		Enabled:  raw.Enabled == nil || *raw.Enabled,
		Required: required,
	}, nil
}

func buildRebootRequired(raw *fileRebootRequired) (RebootRequiredConfig, error) {
	if raw == nil {
		return defaultRebootRequired(), nil
	}
	interval, err := parseRebootRequiredInterval(raw.CheckInterval)
	if err != nil {
		return RebootRequiredConfig{}, err
	}
	grace, err := parseRebootRequiredGrace(raw.Grace)
	if err != nil {
		return RebootRequiredConfig{}, err
	}
	cooldown, err := parseRebootRequiredCooldown(raw.Cooldown)
	if err != nil {
		return RebootRequiredConfig{}, err
	}
	return RebootRequiredConfig{
		Enabled:       raw.Enabled == nil || *raw.Enabled,
		CheckInterval: interval,
		Grace:         grace,
		Cooldown:      cooldown,
	}, nil
}

func parseRebootRequiredInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultRebootRequiredInterval, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("reboot.required.check_interval: %w", err)
	}
	if parsed < minRebootRequiredInterval || parsed > maxRebootRequiredInterval {
		return 0, fmt.Errorf("reboot.required.check_interval must be between %s and %s", minRebootRequiredInterval, maxRebootRequiredInterval)
	}
	return parsed, nil
}

func parseRebootRequiredGrace(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultRebootRequiredGrace, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("reboot.required.grace: %w", err)
	}
	if parsed < 0 || parsed > maxRebootRequiredGrace {
		return 0, fmt.Errorf("reboot.required.grace must be between 0s and %s", maxRebootRequiredGrace)
	}
	return parsed, nil
}

func parseRebootRequiredCooldown(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultRebootRequiredCooldown, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("reboot.required.cooldown: %w", err)
	}
	if parsed != 0 && (parsed < minRebootRequiredCooldown || parsed > maxRebootRequiredCooldown) {
		return 0, fmt.Errorf("reboot.required.cooldown must be between %s and %s, or 0s to report once per boot", minRebootRequiredCooldown, maxRebootRequiredCooldown)
	}
	return parsed, nil
}
