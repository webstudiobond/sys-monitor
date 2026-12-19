package config

import (
	"errors"
	"fmt"
	"time"
)

const (
	defaultStorageBurst    = 30 * time.Second
	minStorageBurst        = time.Second
	maxStorageBurst        = 5 * time.Minute
	defaultStorageCooldown = time.Hour
	minStorageCooldown     = time.Minute
	maxStorageCooldown     = 24 * time.Hour
)

type fileStorage struct {
	Enabled  *bool  `json:"enabled"`
	Burst    string `json:"burst"`
	Cooldown string `json:"cooldown"`
}

func buildStorage(raw *fileStorage) (StorageConfig, error) {
	if raw == nil {
		return StorageConfig{Enabled: true, Burst: defaultStorageBurst, Cooldown: defaultStorageCooldown}, nil
	}

	burst := defaultStorageBurst
	if raw.Burst != "" {
		parsed, err := time.ParseDuration(raw.Burst)
		if err != nil {
			return StorageConfig{}, fmt.Errorf("storage.burst: %w", err)
		}
		if parsed < 0 {
			return StorageConfig{}, errors.New("storage.burst must not be negative")
		}
		if (parsed != 0 && parsed < minStorageBurst) || parsed > maxStorageBurst {
			return StorageConfig{}, fmt.Errorf("storage.burst must be between %s and %s, or 0s to report the first error at once",
				minStorageBurst, maxStorageBurst)
		}
		burst = parsed
	}

	cooldown := defaultStorageCooldown
	if raw.Cooldown != "" {
		parsed, err := time.ParseDuration(raw.Cooldown)
		if err != nil {
			return StorageConfig{}, fmt.Errorf("storage.cooldown: %w", err)
		}
		if parsed < minStorageCooldown || parsed > maxStorageCooldown {
			return StorageConfig{}, fmt.Errorf("storage.cooldown must be between %s and %s", minStorageCooldown, maxStorageCooldown)
		}
		cooldown = parsed
	}

	return StorageConfig{Enabled: raw.Enabled == nil || *raw.Enabled, Burst: burst, Cooldown: cooldown}, nil
}
