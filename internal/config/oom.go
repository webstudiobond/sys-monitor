package config

import (
	"errors"
	"fmt"
	"time"
)

const (
	defaultOOMWindow = 15 * time.Minute
	minOOMWindow     = time.Minute
	maxOOMWindow     = time.Hour
)

type fileOOM struct {
	Enabled *bool  `json:"enabled"`
	Window  string `json:"window"`
}

func buildOOM(raw *fileOOM) (OOMConfig, error) {
	if raw == nil {
		return OOMConfig{Enabled: true, Window: defaultOOMWindow}, nil
	}

	window := defaultOOMWindow
	if raw.Window != "" {
		parsed, err := parseOOMWindow(raw.Window)
		if err != nil {
			return OOMConfig{}, err
		}
		window = parsed
	}

	return OOMConfig{Enabled: raw.Enabled == nil || *raw.Enabled, Window: window}, nil
}

func parseOOMWindow(raw string) (time.Duration, error) {
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("oom.window: %w", err)
	}
	if parsed < 0 {
		return 0, errors.New("oom.window must not be negative")
	}
	if parsed != 0 && (parsed < minOOMWindow || parsed > maxOOMWindow) {
		return 0, fmt.Errorf("oom.window must be between %s and %s, or 0s to report every kill on its own", minOOMWindow, maxOOMWindow)
	}
	return parsed, nil
}
