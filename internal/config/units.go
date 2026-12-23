package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	defaultUnitsCheckInterval   = time.Minute
	minUnitsCheckInterval       = 15 * time.Second
	maxWatchedUnits             = 32
	maxUnitNameLength           = 256
	defaultUnitRestartThreshold = 3
	minUnitRestartThreshold     = 2
	maxUnitRestartThreshold     = 100
	defaultUnitRestartWindow    = 15 * time.Minute
	minUnitRestartWindow        = time.Minute
	maxUnitRestartWindow        = 24 * time.Hour
	defaultUnitRestartCooldown  = time.Hour
	minUnitRestartCooldown      = 5 * time.Minute
	maxUnitRestartCooldown      = 24 * time.Hour
)

var (
	unitNamePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@_.:-]*$`)
	validUnitSuffixes = []string{
		".service",
		".socket",
		".timer",
		".mount",
		".automount",
		".swap",
		".target",
		".path",
		".slice",
		".scope",
	}
)

type fileUnits struct {
	Restarts      *fileUnitRestarts `json:"restarts"`
	CheckInterval string            `json:"check_interval"`
	Watch         []string          `json:"watch"`
}

type fileUnitRestarts struct {
	Enabled   *bool  `json:"enabled"`
	Threshold *int   `json:"threshold"`
	Window    string `json:"window"`
	Cooldown  string `json:"cooldown"`
}

func defaultUnitRestarts() UnitRestartsConfig {
	return UnitRestartsConfig{
		Enabled:   true,
		Threshold: defaultUnitRestartThreshold,
		Window:    defaultUnitRestartWindow,
		Cooldown:  defaultUnitRestartCooldown,
	}
}

func buildUnits(raw *fileUnits) (UnitsConfig, error) {
	if raw == nil {
		return UnitsConfig{CheckInterval: defaultUnitsCheckInterval}, nil
	}

	interval, err := parseUnitsCheckInterval(raw.CheckInterval)
	if err != nil {
		return UnitsConfig{}, err
	}
	watch, err := parseWatchedUnits(raw.Watch)
	if err != nil {
		return UnitsConfig{}, err
	}
	restarts, err := buildUnitRestarts(raw.Restarts)
	if err != nil {
		return UnitsConfig{}, err
	}

	return UnitsConfig{
		Watch:         watch,
		CheckInterval: interval,
		Restarts:      restarts,
	}, nil
}

func buildUnitRestarts(raw *fileUnitRestarts) (UnitRestartsConfig, error) {
	if raw == nil {
		return defaultUnitRestarts(), nil
	}
	threshold := defaultUnitRestartThreshold
	if raw.Threshold != nil {
		if *raw.Threshold < minUnitRestartThreshold || *raw.Threshold > maxUnitRestartThreshold {
			return UnitRestartsConfig{}, fmt.Errorf("units.restarts.threshold must be between %d and %d", minUnitRestartThreshold, maxUnitRestartThreshold)
		}
		threshold = *raw.Threshold
	}
	window, err := parseUnitRestartDuration(raw.Window, "units.restarts.window", defaultUnitRestartWindow, minUnitRestartWindow, maxUnitRestartWindow)
	if err != nil {
		return UnitRestartsConfig{}, err
	}
	cooldown, err := parseUnitRestartDuration(raw.Cooldown, "units.restarts.cooldown", defaultUnitRestartCooldown, minUnitRestartCooldown, maxUnitRestartCooldown)
	if err != nil {
		return UnitRestartsConfig{}, err
	}
	return UnitRestartsConfig{
		Enabled:   raw.Enabled == nil || *raw.Enabled,
		Threshold: threshold,
		Window:    window,
		Cooldown:  cooldown,
	}, nil
}

func parseUnitRestartDuration(raw, field string, fallback, low, high time.Duration) (time.Duration, error) {
	if raw == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", field, err)
	}
	if parsed < low || parsed > high {
		return 0, fmt.Errorf("%s must be between %s and %s", field, low, high)
	}
	return parsed, nil
}

func parseUnitsCheckInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultUnitsCheckInterval, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("units.check_interval: %w", err)
	}
	if parsed < minUnitsCheckInterval {
		return 0, fmt.Errorf("units.check_interval must be at least %s", minUnitsCheckInterval)
	}
	return parsed, nil
}

func parseWatchedUnits(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("units.watch must contain at least one unit")
	}
	if len(raw) > maxWatchedUnits {
		return nil, fmt.Errorf("units.watch must contain at most %d units", maxWatchedUnits)
	}

	watch := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, entry := range raw {
		if err := validateUnitName(entry); err != nil {
			return nil, fmt.Errorf("units.watch[%d]: %w", i, err)
		}
		if _, dup := seen[entry]; dup {
			return nil, fmt.Errorf("units.watch[%d] duplicates %q", i, entry)
		}
		seen[entry] = struct{}{}
		watch = append(watch, entry)
	}
	return watch, nil
}

func validateUnitName(name string) error {
	if name == "" {
		return errors.New("unit name must not be empty")
	}
	if len(name) > maxUnitNameLength {
		return fmt.Errorf("must not exceed %d characters", maxUnitNameLength)
	}
	if !unitNamePattern.MatchString(name) {
		return errors.New("unit name contains unsupported characters")
	}
	if strings.Contains(name, "..") || strings.Contains(name, "@.") {
		return errors.New("is malformed or an uninstantiated template unit")
	}
	if !slices.ContainsFunc(validUnitSuffixes, func(suffix string) bool {
		return strings.HasSuffix(name, suffix)
	}) {
		return errors.New("must end with a recognized systemd unit suffix")
	}
	return nil
}
