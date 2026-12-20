package config

import (
	"fmt"
	"time"
)

const (
	defaultNTPCheckInterval = 5 * time.Minute
	minNTPCheckInterval     = time.Minute
	maxNTPCheckInterval     = time.Hour
	defaultNTPGrace         = 10 * time.Minute
	maxNTPGrace             = 24 * time.Hour
	defaultNTPCooldown      = time.Hour
	minNTPCooldown          = time.Minute
	maxNTPCooldown          = 24 * time.Hour
)

type fileNTP struct {
	Enabled       *bool  `json:"enabled"`
	CheckInterval string `json:"check_interval"`
	Grace         string `json:"grace"`
	Cooldown      string `json:"cooldown"`
}

func buildNTP(raw *fileNTP) (NTPConfig, error) {
	if raw == nil {
		return NTPConfig{CheckInterval: defaultNTPCheckInterval, Grace: defaultNTPGrace, Cooldown: defaultNTPCooldown}, nil
	}

	interval, err := parseNTPCheckInterval(raw.CheckInterval)
	if err != nil {
		return NTPConfig{}, err
	}
	grace, err := parseNTPGrace(raw.Grace)
	if err != nil {
		return NTPConfig{}, err
	}
	cooldown, err := parseNTPCooldown(raw.Cooldown)
	if err != nil {
		return NTPConfig{}, err
	}
	return NTPConfig{
		Enabled:       raw.Enabled == nil || *raw.Enabled,
		CheckInterval: interval,
		Grace:         grace,
		Cooldown:      cooldown,
	}, nil
}

func parseNTPCheckInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultNTPCheckInterval, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("ntp.check_interval: %w", err)
	}
	if parsed < minNTPCheckInterval || parsed > maxNTPCheckInterval {
		return 0, fmt.Errorf("ntp.check_interval must be between %s and %s", minNTPCheckInterval, maxNTPCheckInterval)
	}
	return parsed, nil
}

func parseNTPGrace(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultNTPGrace, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("ntp.grace: %w", err)
	}
	if parsed < 0 || parsed > maxNTPGrace {
		return 0, fmt.Errorf("ntp.grace must be between 0s and %s", maxNTPGrace)
	}
	return parsed, nil
}

func parseNTPCooldown(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultNTPCooldown, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("ntp.cooldown: %w", err)
	}
	if parsed != 0 && (parsed < minNTPCooldown || parsed > maxNTPCooldown) {
		return 0, fmt.Errorf("ntp.cooldown must be between %s and %s, or 0s to report an unsynchronized clock once", minNTPCooldown, maxNTPCooldown)
	}
	return parsed, nil
}
