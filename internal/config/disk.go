package config

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultDiskCheckInterval  = 5 * time.Minute
	minDiskCheckInterval      = time.Minute
	maxDiskCheckInterval      = 24 * time.Hour
	defaultDiskCooldown       = 6 * time.Hour
	maxDiskCooldown           = 7 * 24 * time.Hour
	defaultDiskEscalationStep = 5
	minDiskEscalationStep     = 1
	maxDiskEscalationStep     = 50
	maxDiskMounts             = 8
	minDiskThresholdPct       = 1
	maxDiskThresholdPct       = 99
	defaultReadOnlyInterval   = 30 * time.Second
	minReadOnlyInterval       = 10 * time.Second
	maxReadOnlyInterval       = time.Hour
)

type fileDisk struct {
	EscalationStepPct *int            `json:"escalation_step_pct"`
	ReadOnly          *fileReadOnly   `json:"read_only"`
	CheckInterval     string          `json:"check_interval"`
	Cooldown          string          `json:"cooldown"`
	Mounts            []fileDiskMount `json:"mounts"`
}

type fileDiskMount struct {
	ThresholdPct      *int   `json:"threshold_pct"`
	InodeThresholdPct *int   `json:"inode_threshold_pct"`
	Path              string `json:"path"`
	ReadOnly          bool   `json:"read_only"`
}

type fileReadOnly struct {
	Enabled       *bool  `json:"enabled"`
	CheckInterval string `json:"check_interval"`
}

func buildDisk(raw *fileDisk) (DiskConfig, error) {
	if raw == nil {
		return DiskConfig{
			CheckInterval:     defaultDiskCheckInterval,
			Cooldown:          defaultDiskCooldown,
			EscalationStepPct: defaultDiskEscalationStep,
			Mounts:            []DiskMountConfig{{Path: "/"}},
			ReadOnly:          ReadOnlyConfig{Enabled: true, CheckInterval: defaultReadOnlyInterval},
		}, nil
	}

	interval, err := parseBoundedDuration(raw.CheckInterval, "disk.check_interval", defaultDiskCheckInterval, minDiskCheckInterval, maxDiskCheckInterval)
	if err != nil {
		return DiskConfig{}, err
	}
	cooldown, err := parseBoundedDuration(raw.Cooldown, "disk.cooldown", defaultDiskCooldown, 0, maxDiskCooldown)
	if err != nil {
		return DiskConfig{}, err
	}
	step, err := parseDiskEscalationStep(raw.EscalationStepPct)
	if err != nil {
		return DiskConfig{}, err
	}
	mounts, err := parseDiskMounts(raw.Mounts)
	if err != nil {
		return DiskConfig{}, err
	}
	readOnly, err := parseDiskReadOnly(raw.ReadOnly)
	if err != nil {
		return DiskConfig{}, err
	}

	return DiskConfig{
		Mounts:            mounts,
		CheckInterval:     interval,
		Cooldown:          cooldown,
		EscalationStepPct: step,
		ReadOnly:          readOnly,
	}, nil
}

func parseDiskEscalationStep(raw *int) (int, error) {
	if raw == nil {
		return defaultDiskEscalationStep, nil
	}
	if *raw < minDiskEscalationStep || *raw > maxDiskEscalationStep {
		return 0, fmt.Errorf("disk.escalation_step_pct must be between %d and %d", minDiskEscalationStep, maxDiskEscalationStep)
	}
	return *raw, nil
}

func parseDiskMounts(raw []fileDiskMount) ([]DiskMountConfig, error) {
	if len(raw) == 0 {
		return nil, errors.New("disk.mounts must contain at least one mount")
	}
	if len(raw) > maxDiskMounts {
		return nil, fmt.Errorf("disk.mounts must contain at most %d mounts", maxDiskMounts)
	}

	mounts := make([]DiskMountConfig, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, entry := range raw {
		mountPath, err := validateMountPath(entry.Path)
		if err != nil {
			return nil, fmt.Errorf("disk.mounts[%d].path: %w", i, err)
		}
		if _, dup := seen[mountPath]; dup {
			return nil, fmt.Errorf("disk.mounts[%d].path duplicates %q", i, mountPath)
		}
		seen[mountPath] = struct{}{}

		thresholdPct, err := parseDiskThreshold(entry.ThresholdPct, "threshold_pct")
		if err != nil {
			return nil, fmt.Errorf("disk.mounts[%d].%w", i, err)
		}
		inodeThresholdPct, err := parseDiskThreshold(entry.InodeThresholdPct, "inode_threshold_pct")
		if err != nil {
			return nil, fmt.Errorf("disk.mounts[%d].%w", i, err)
		}
		mounts = append(mounts, DiskMountConfig{
			Path:              mountPath,
			ThresholdPct:      thresholdPct,
			InodeThresholdPct: inodeThresholdPct,
			ReadOnly:          entry.ReadOnly,
		})
	}
	return mounts, nil
}

func parseDiskReadOnly(raw *fileReadOnly) (ReadOnlyConfig, error) {
	if raw == nil {
		return ReadOnlyConfig{Enabled: true, CheckInterval: defaultReadOnlyInterval}, nil
	}

	interval, err := parseBoundedDuration(raw.CheckInterval, "disk.read_only.check_interval", defaultReadOnlyInterval, minReadOnlyInterval, maxReadOnlyInterval)
	if err != nil {
		return ReadOnlyConfig{}, err
	}
	return ReadOnlyConfig{Enabled: raw.Enabled == nil || *raw.Enabled, CheckInterval: interval}, nil
}

func parseDiskThreshold(raw *int, field string) (int, error) {
	if raw == nil {
		return 0, nil
	}
	if *raw < minDiskThresholdPct || *raw > maxDiskThresholdPct {
		return 0, fmt.Errorf("%s must be between %d and %d or omitted to disable alerts", field, minDiskThresholdPct, maxDiskThresholdPct)
	}
	return *raw, nil
}

func validateMountPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("must not be empty")
	}
	if !utf8.ValidString(raw) {
		return "", errors.New("must be valid UTF-8")
	}
	for _, r := range raw {
		if !unicode.IsPrint(r) {
			return "", errors.New("must not contain non-printable characters")
		}
	}
	if !strings.HasPrefix(raw, "/") {
		return "", errors.New("must be an absolute path")
	}
	cleaned := path.Clean(raw)
	if raw != cleaned || slices.Contains(strings.Split(cleaned, "/"), "..") {
		return "", errors.New("must be a clean canonical path")
	}
	return cleaned, nil
}
