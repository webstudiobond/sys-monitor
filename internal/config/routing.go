package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	minEscalationAfter  = 2
	maxEscalationAfter  = 100
	maxEscalationWindow = 24 * time.Hour
)

var channelNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type fileChannelHeader struct {
	Type string `json:"type"`
}

type fileTelegramChannel struct {
	Type     string `json:"type"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
}

type fileMatrixChannel struct {
	Type              string `json:"type"`
	URL               string `json:"url"`
	RoomID            string `json:"room_id"`
	AccessToken       string `json:"access_token"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
}

type fileNtfyChannel struct {
	Type              string `json:"type"`
	URL               string `json:"url"`
	Topic             string `json:"topic"`
	Token             string `json:"token"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
}

type fileRouting struct {
	Default     *fileRouteRule `json:"default"`
	Audit       *fileRouteRule `json:"audit"`
	Load        *fileRouteRule `json:"load"`
	Disk        *fileRouteRule `json:"disk"`
	Units       *fileRouteRule `json:"units"`
	OOM         *fileRouteRule `json:"oom"`
	Reboot      *fileRouteRule `json:"reboot"`
	Storage     *fileRouteRule `json:"storage"`
	NTP         *fileRouteRule `json:"ntp"`
	Healthcheck *fileRouteRule `json:"healthcheck"`
}

type fileRouteRule struct {
	Escalate *fileEscalationRule `json:"escalate"`
	Channels []string            `json:"channels"`
	Fallback []string            `json:"fallback"`
}

type fileEscalationRule struct {
	Window   string   `json:"window"`
	Channels []string `json:"channels"`
	After    int      `json:"after"`
}

func buildChannels(raw map[string]json.RawMessage) ([]ChannelConfig, map[string]struct{}, error) {
	if len(raw) == 0 {
		return nil, nil, errNoChannels
	}

	names := slices.Sorted(maps.Keys(raw))
	channels := make([]ChannelConfig, 0, len(names))
	known := make(map[string]struct{}, len(names))

	for _, name := range names {
		if !channelNamePattern.MatchString(name) {
			return nil, nil, fmt.Errorf("channels.%s: name must match %s", name, channelNamePattern.String())
		}
		channel, err := decodeChannel(name, raw[name])
		if err != nil {
			return nil, nil, err
		}
		channels = append(channels, channel)
		known[name] = struct{}{}
	}
	return channels, known, nil
}

func decodeChannel(name string, raw json.RawMessage) (ChannelConfig, error) {
	var header fileChannelHeader
	if err := json.Unmarshal(raw, &header); err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s: decode type: %w", name, err)
	}

	channelType := strings.TrimSpace(header.Type)
	switch channelType {
	case ChannelTypeTelegram:
		return buildTelegramChannel(name, raw)
	case ChannelTypeMatrix:
		return buildMatrixChannel(name, raw)
	case ChannelTypeNtfy:
		return buildNtfyChannel(name, raw)
	default:
		return ChannelConfig{}, fmt.Errorf("channels.%s.type must be telegram, matrix, or ntfy", name)
	}
}

func buildTelegramChannel(name string, raw json.RawMessage) (ChannelConfig, error) {
	var input fileTelegramChannel
	if err := decodeStrictJSON(raw, &input); err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s: %w", name, err)
	}

	cfg := TelegramConfig{
		BotToken: input.BotToken,
		ChatID:   strings.TrimSpace(input.ChatID),
	}
	if len(cfg.BotToken) > maxTokenLength || !telegramTokenPattern.MatchString(cfg.BotToken) {
		return ChannelConfig{}, fmt.Errorf("channels.%s.bot_token format is invalid", name)
	}
	chatID, err := strconv.ParseInt(cfg.ChatID, 10, 64)
	if err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s.chat_id must be an integer: %w", name, err)
	}
	if chatID == 0 {
		return ChannelConfig{}, fmt.Errorf("channels.%s.chat_id must not be zero", name)
	}
	return ChannelConfig{Name: name, Type: ChannelTypeTelegram, Telegram: cfg}, nil
}

func buildMatrixChannel(name string, raw json.RawMessage) (ChannelConfig, error) {
	var input fileMatrixChannel
	if err := decodeStrictJSON(raw, &input); err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s: %w", name, err)
	}

	cfg := MatrixConfig{
		URL:               strings.TrimSpace(input.URL),
		RoomID:            strings.TrimSpace(input.RoomID),
		AccessToken:       input.AccessToken,
		AllowInsecureHTTP: input.AllowInsecureHTTP,
	}
	if err := validateURL("channels."+name+".url", cfg.URL, cfg.AllowInsecureHTTP); err != nil {
		return ChannelConfig{}, err
	}
	if err := validateRoomID(cfg.RoomID); err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s.room_id format is invalid: %w", name, err)
	}
	if err := validateBearerToken("channels."+name+".access_token", cfg.AccessToken, true); err != nil {
		return ChannelConfig{}, err
	}
	return ChannelConfig{Name: name, Type: ChannelTypeMatrix, Matrix: cfg}, nil
}

func buildNtfyChannel(name string, raw json.RawMessage) (ChannelConfig, error) {
	var input fileNtfyChannel
	if err := decodeStrictJSON(raw, &input); err != nil {
		return ChannelConfig{}, fmt.Errorf("channels.%s: %w", name, err)
	}

	cfg := NtfyConfig{
		URL:               strings.TrimSpace(input.URL),
		Topic:             strings.TrimSpace(input.Topic),
		Token:             input.Token,
		AllowInsecureHTTP: input.AllowInsecureHTTP,
	}
	if err := validateURL("channels."+name+".url", cfg.URL, cfg.AllowInsecureHTTP); err != nil {
		return ChannelConfig{}, err
	}
	if !ntfyTopicPattern.MatchString(cfg.Topic) {
		return ChannelConfig{}, fmt.Errorf("channels.%s.topic format is invalid: must contain only letters, digits, underscores, or dashes", name)
	}
	if len(cfg.Topic) > maxNtfyTopicLength {
		return ChannelConfig{}, fmt.Errorf("channels.%s.topic must not exceed %d characters", name, maxNtfyTopicLength)
	}
	if err := validateBearerToken("channels."+name+".token", cfg.Token, false); err != nil {
		return ChannelConfig{}, err
	}
	return ChannelConfig{Name: name, Type: ChannelTypeNtfy, Ntfy: cfg}, nil
}

func buildRouting(raw *fileRouting, known map[string]struct{}) (RoutingConfig, error) {
	if raw == nil {
		return RoutingConfig{}, nil
	}

	var cfg RoutingConfig
	for _, entry := range []struct {
		target  **RouteRule
		src     *fileRouteRule
		oneShot string
		scope   string
	}{
		{target: &cfg.Default, src: raw.Default, scope: "routing.default"},
		{target: &cfg.Audit, src: raw.Audit, scope: "routing.audit"},
		{target: &cfg.Load, src: raw.Load, scope: "routing.load"},
		{target: &cfg.Disk, src: raw.Disk, scope: "routing.disk"},
		{target: &cfg.Units, src: raw.Units, scope: "routing.units"},
		{target: &cfg.OOM, src: raw.OOM, scope: "routing.oom"},
		{target: &cfg.Reboot, src: raw.Reboot, scope: "routing.reboot", oneShot: "reboot reports"},
		{target: &cfg.Storage, src: raw.Storage, scope: "routing.storage"},
		{target: &cfg.NTP, src: raw.NTP, scope: "routing.ntp"},
		{target: &cfg.Healthcheck, src: raw.Healthcheck, scope: "routing.healthcheck", oneShot: "healthchecks"},
	} {
		if entry.src == nil {
			continue
		}
		rule, err := buildRouteRule(entry.scope, entry.src, known, entry.oneShot)
		if err != nil {
			return RoutingConfig{}, err
		}
		*entry.target = rule
	}
	return cfg, nil
}

func buildRouteRule(scope string, raw *fileRouteRule, known map[string]struct{}, oneShot string) (*RouteRule, error) {
	channels, primarySet, err := validateChannelList(scope+".channels", raw.Channels, known, true)
	if err != nil {
		return nil, err
	}

	var escalate *EscalationRule
	var escalateSet map[string]struct{}
	if raw.Escalate != nil {
		if oneShot != "" {
			return nil, fmt.Errorf("%s.escalate is not supported for one-shot %s", scope, oneShot)
		}
		escalate, escalateSet, err = buildEscalationRule(scope+".escalate", raw.Escalate, known, primarySet)
		if err != nil {
			return nil, err
		}
	}

	fallback, fallbackSet, err := validateChannelList(scope+".fallback", raw.Fallback, known, false)
	if err != nil {
		return nil, err
	}
	for name := range fallbackSet {
		if _, ok := primarySet[name]; ok {
			return nil, fmt.Errorf("%s.fallback channel %q duplicates channels", scope, name)
		}
		if _, ok := escalateSet[name]; ok {
			return nil, fmt.Errorf("%s.fallback channel %q duplicates escalate.channels", scope, name)
		}
	}

	return &RouteRule{Channels: channels, Escalate: escalate, Fallback: fallback}, nil
}

func buildEscalationRule(scope string, raw *fileEscalationRule, known, primary map[string]struct{}) (*EscalationRule, map[string]struct{}, error) {
	if raw.After < minEscalationAfter || raw.After > maxEscalationAfter {
		return nil, nil, fmt.Errorf("%s.after must be between %d and %d", scope, minEscalationAfter, maxEscalationAfter)
	}
	window, err := time.ParseDuration(raw.Window)
	if err != nil {
		return nil, nil, fmt.Errorf("%s.window: %w", scope, err)
	}
	if window <= 0 || window > maxEscalationWindow {
		return nil, nil, fmt.Errorf("%s.window must be positive and at most %s", scope, maxEscalationWindow)
	}

	channels, set, err := validateChannelList(scope+".channels", raw.Channels, known, true)
	if err != nil {
		return nil, nil, err
	}
	for name := range set {
		if _, ok := primary[name]; ok {
			return nil, nil, fmt.Errorf("%s.channels %q is already in primary channels", scope, name)
		}
	}

	return &EscalationRule{After: raw.After, Window: window, Channels: channels}, set, nil
}

func validateChannelList(scope string, items []string, known map[string]struct{}, required bool) (result []string, seen map[string]struct{}, err error) {
	if len(items) == 0 {
		if required {
			return nil, nil, fmt.Errorf("%s must contain at least one channel", scope)
		}
		return nil, nil, nil
	}

	result = make([]string, 0, len(items))
	seen = make(map[string]struct{}, len(items))
	for _, rawName := range items {
		name := strings.TrimSpace(rawName)
		if _, ok := known[name]; !ok {
			return nil, nil, fmt.Errorf("%s references unknown channel %q", scope, rawName)
		}
		if _, duplicate := seen[name]; duplicate {
			return nil, nil, fmt.Errorf("%s contains duplicate channel %q", scope, name)
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result, seen, nil
}
