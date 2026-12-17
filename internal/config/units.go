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
	defaultUnitsCheckInterval = time.Minute
	minUnitsCheckInterval     = 15 * time.Second
	maxWatchedUnits           = 32
	maxUnitNameLength         = 256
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
	CheckInterval string   `json:"check_interval"`
	Watch         []string `json:"watch"`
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

	return UnitsConfig{
		Watch:         watch,
		CheckInterval: interval,
	}, nil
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
