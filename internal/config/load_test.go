package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadFileAppliesDefaults(t *testing.T) {
	t.Parallel()

	body := `{"server_name": "  srv-minimal  ", "load": {"threshold": 2}, ` +
		`"channels": {"tg": {"type": "telegram", "bot_token": "987654321:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", "chat_id": "42"}}}`
	dir := writeTrustedConfig(t, body)

	cfg, err := loadFromDir(t.Context(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.ServerName != "srv-minimal" || cfg.Load.CheckInterval != defaultCheckInterval || cfg.Load.Cooldown != defaultLoadCooldown || cfg.Load.Threshold != 2 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.Audit.RepeatWindow != 0 || len(cfg.Audit.Whitelist) != 0 {
		t.Fatalf("expected a disabled repeat window and an empty whitelist, got %+v", cfg.Audit)
	}
	if len(cfg.Channels) != 1 || cfg.Channels[0].Name != "tg" || cfg.Channels[0].Telegram.ChatID != "42" {
		t.Fatalf("unexpected channels: %+v", cfg.Channels)
	}
}

func TestLoadFileRequiresNotifier(t *testing.T) {
	t.Parallel()

	dir := writeTrustedConfig(t, `{"server_name": "srv-alone", "load": {"threshold": 2.5}}`)

	_, err := loadFromDir(t.Context(), dir)
	if err == nil || !errors.Is(err, errNoChannels) {
		t.Fatalf("expected missing notifier error, got %v", err)
	}
}

func TestLoadFileParsesFingerprintRule(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("laptop key")
	body := `{"server_name": "srv-keys", "load": {"threshold": 1.5}, "audit": {"repeat_window": "0s", ` +
		`"whitelist": [{"fingerprint": ["` + fingerprint + `"]}]}, ` +
		`"channels": {"primary": {"type": "ntfy", "url": "https://ntfy.example.net", "topic": "srv_keys"}}}`
	dir := writeTrustedConfig(t, body)

	cfg, err := loadFromDir(t.Context(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(cfg.Audit.Whitelist) != 1 || !slices.Equal(cfg.Audit.Whitelist[0].Fingerprints, []string{fingerprint}) {
		t.Fatalf("expected the fingerprint rule to be parsed, got %+v", cfg.Audit.Whitelist)
	}
	if cfg.Audit.Whitelist[0].User != "" || len(cfg.Audit.Whitelist[0].Prefixes) != 0 {
		t.Fatalf("expected a fingerprint-only rule, got %+v", cfg.Audit.Whitelist[0])
	}
}

func TestLoadFileTreatsNullWhitelistListsAsUnset(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		value    string
		wantIPs  int
		wantKeys int
	}{
		{name: "null ip list", value: `{"user": "deploy", "ip": null, "fingerprint": ["` + fakeFingerprint("null ip key") + `"]}`, wantKeys: 1},
		{name: "null fingerprint list", value: `{"user": "deploy", "ip": ["192.0.2.10"], "fingerprint": null}`, wantIPs: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := mutateConfig(t, `{"user": "deploy", "ip": ["192.0.2.10"]}`, tc.value)
			dir := writeTrustedConfig(t, body)

			cfg, err := loadFromDir(t.Context(), dir)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rule := cfg.Audit.Whitelist[0]; rule.User == "" || len(rule.Prefixes) != tc.wantIPs || len(rule.Fingerprints) != tc.wantKeys {
				t.Fatalf("expected null list to stay unset, got %+v", rule)
			}
		})
	}
}

func TestLoadFileRejectsInvalidWhitelistList(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "string instead of a list", value: `"ip": "192.0.2.10"`, wantErr: "cannot unmarshal string"},
		{name: "number instead of a list", value: `"ip": 42`, wantErr: "cannot unmarshal number"},
		{name: "boolean instead of a list", value: `"ip": true`, wantErr: "cannot unmarshal bool"},
		{name: "object instead of a list", value: `"ip": {"address": "192.0.2.10"}`, wantErr: "cannot unmarshal object"},
		{name: "array instead of the user", value: `"user": ["deploy"], "ip": ["192.0.2.10"]`, wantErr: "cannot unmarshal array"},
		{name: "unknown whitelist field", value: `"ips": ["192.0.2.10"], "ip": ["192.0.2.10"]`, wantErr: `unknown field "ips"`},
		{name: "nested array instead of a value", value: `"ip": [["192.0.2.10"]]`, wantErr: "cannot unmarshal array"},
		{name: "number instead of a value", value: `"ip": [42]`, wantErr: "cannot unmarshal number"},
		{name: "object instead of a value", value: `"ip": [{"address": "192.0.2.10"}]`, wantErr: "cannot unmarshal object"},
		{name: "null instead of a value", value: `"ip": [null]`, wantErr: "ip[0] must not be empty"},
		{name: "empty list", value: `"ip": []`, wantErr: "ip must contain at least one value"},
		{name: "malformed fingerprint", value: `"fingerprint": ["MD5:aa:bb"]`, wantErr: "fingerprint[0] must be a SHA256"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := writeTrustedConfig(t, mutateConfig(t, `"ip": ["192.0.2.10"]`, tc.value))
			_, err := loadFromDir(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadFileShippedExampleStaysValid(t *testing.T) {
	t.Parallel()

	example := os.DirFS(filepath.Join("..", "..", "examples", "etc", "sys-monitor"))
	dir := newConfigDir(t)
	if err := os.CopyFS(dir, example); err != nil {
		t.Fatalf("copy the shipped example: %v", err)
	}
	chmodConfigEntry(t, filepath.Join(dir, "config.json"), 0o400)

	cfg, err := loadFromDir(t.Context(), dir)
	if err != nil {
		t.Fatalf("the shipped example must stay loadable: %v", err)
	}
	if len(cfg.Channels) != 6 {
		t.Fatalf("expected the example to demonstrate six channels, got %+v", cfg.Channels)
	}
	assertExampleRouting(t, &cfg.Routing)
	wantMounts := []DiskMountConfig{
		{Path: "/", ThresholdPct: 85, InodeThresholdPct: 90},
		{Path: "/home", ThresholdPct: 85},
		{Path: "/var"},
	}
	if !slices.Equal(cfg.Disk.Mounts, wantMounts) {
		t.Fatalf("expected the example to demonstrate every mount mode, got %+v", cfg.Disk.Mounts)
	}
	if len(cfg.Units.Watch) != 2 {
		t.Fatalf("unexpected example units settings: %+v", cfg.Units)
	}
	if cfg.Load.CheckInterval != defaultCheckInterval || cfg.Load.Cooldown != defaultLoadCooldown || cfg.Load.Threshold != 4 {
		t.Fatalf("unexpected example load settings: %+v", cfg.Load)
	}
	if cfg.Audit.RepeatWindow != 0 {
		t.Fatalf("expected a disabled repeat window, got %+v", cfg.Audit)
	}
	assertExampleWhitelist(t, cfg.Audit.Whitelist)
	assertExampleMonitors(t, cfg)
}

func assertExampleMonitors(t *testing.T, cfg *Config) {
	t.Helper()

	if !cfg.OOM.Enabled || cfg.OOM.Window != 15*time.Minute {
		t.Fatalf("unexpected example OOM settings: %+v", cfg.OOM)
	}
	if !cfg.Reboot.Enabled {
		t.Fatalf("unexpected example reboot settings: %+v", cfg.Reboot)
	}
	if !cfg.Storage.Enabled || cfg.Storage.Burst != 30*time.Second || cfg.Storage.Cooldown != time.Hour {
		t.Fatalf("unexpected example storage settings: %+v", cfg.Storage)
	}
	if cfg.NTP.Enabled || cfg.NTP.CheckInterval != defaultNTPCheckInterval || cfg.NTP.Grace != defaultNTPGrace || cfg.NTP.Cooldown != defaultNTPCooldown {
		t.Fatalf("expected the example to demonstrate a switched off clock monitor with the default timings, got %+v", cfg.NTP)
	}
}

func assertExampleRouting(t *testing.T, routing *RoutingConfig) {
	t.Helper()

	rules := []struct {
		rule *RouteRule
		name string
	}{
		{name: "default", rule: routing.Default},
		{name: "audit", rule: routing.Audit},
		{name: "load", rule: routing.Load},
		{name: "disk", rule: routing.Disk},
		{name: "units", rule: routing.Units},
		{name: "oom", rule: routing.OOM},
		{name: "reboot", rule: routing.Reboot},
		{name: "storage", rule: routing.Storage},
		{name: "ntp", rule: routing.NTP},
		{name: "healthcheck", rule: routing.Healthcheck},
	}
	for _, tc := range rules {
		if tc.rule == nil {
			t.Fatalf("expected example routing.%s to be configured", tc.name)
		}
	}
}

func assertExampleWhitelist(t *testing.T, rules []WhitelistRule) {
	t.Helper()

	if len(rules) != 4 {
		t.Fatalf("expected four rules in the example, got %+v", rules)
	}

	tests := []struct {
		name         string
		rule         WhitelistRule
		prefixBits   int
		prefixes     int
		fingerprints int
		wantAccount  bool
	}{
		{name: "address rule", rule: rules[0], prefixes: 1, prefixBits: 32, wantAccount: true},
		{name: "multi network rule", rule: rules[1], prefixes: 2, prefixBits: 24, wantAccount: true},
		{name: "combined rule", rule: rules[2], prefixes: 2, prefixBits: 32, fingerprints: 1, wantAccount: true},
		{name: "multi key rule", rule: rules[3], fingerprints: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.wantAccount != (tc.rule.User != "") {
				t.Fatalf("unexpected account, got %+v", tc.rule)
			}
			if len(tc.rule.Prefixes) != tc.prefixes || len(tc.rule.Fingerprints) != tc.fingerprints {
				t.Fatalf("unexpected list sizes, got %+v", tc.rule)
			}
			for _, prefix := range tc.rule.Prefixes {
				if prefix.Bits() != tc.prefixBits {
					t.Fatalf("unexpected prefix %s, got %+v", prefix, tc.rule)
				}
			}
			for _, fingerprint := range tc.rule.Fingerprints {
				if !fingerprintPattern.MatchString(fingerprint) {
					t.Fatalf("unexpected fingerprint %q, got %+v", fingerprint, tc.rule)
				}
			}
		})
	}
	assertDistinctAccounts(t, rules)
}

func assertDistinctAccounts(t *testing.T, rules []WhitelistRule) {
	t.Helper()

	if rules[0].User == rules[1].User || rules[0].User == rules[2].User || rules[1].User == rules[2].User {
		t.Fatalf("expected the example rules to use distinct accounts, got %+v", rules)
	}
}

func TestLoadFileRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		old     string
		new     string
		name    string
		wantErr string
	}{
		{name: "broken json", old: `"threshold": 3.5`, new: `"threshold": 3.5,,`, wantErr: "decode json"},
		{name: "trailing data", old: "\n}", new: "\n} {}", wantErr: "trailing data"},
		{
			name:    "unknown top level field",
			old:     `"server_name": "srv-example-01",`,
			new:     `"server_name": "srv-example-01", "log_level": "debug",`,
			wantErr: `unknown field "log_level"`,
		},
		{
			name:    "unknown nested field",
			old:     "\"threshold\": 3.5\n  },",
			new:     "\"threshold\": 3.5, \"psi\": true\n  },",
			wantErr: `unknown field "psi"`,
		},
		{name: "missing server name", old: "\"server_name\": \"srv-example-01\",\n", new: "", wantErr: "server_name must not be empty"},
		{name: "blank server name", old: `"srv-example-01"`, new: `"   "`, wantErr: "server_name must not be empty"},
		{
			name:    "invalid server name",
			old:     "\"srv-example-01\",\n  \"load\"",
			new:     "\"srv;01\",\n  \"load\"",
			wantErr: "server_name may contain only",
		},
		{
			name:    "server name exceeds max length",
			old:     `"srv-example-01"`,
			new:     `"` + strings.Repeat("s", maxServerNameLength+1) + `"`,
			wantErr: "server_name must not exceed 128 characters",
		},
		{name: "missing threshold", old: ",\n    \"threshold\": 3.5", new: "", wantErr: "load.threshold"},
		{
			name:    "zero threshold",
			old:     "\"load\": {\n    \"check_interval\": \"40s\",\n    \"threshold\": 3.5",
			new:     "\"load\": {\n    \"check_interval\": \"40s\",\n    \"threshold\": 0",
			wantErr: "positive number",
		},
		{
			name:    "negative threshold",
			old:     "\"40s\",\n    \"threshold\": 3.5",
			new:     "\"40s\",\n    \"threshold\": -1",
			wantErr: "must be a positive",
		},
		{name: "bad interval", old: `"check_interval": "40s"`, new: `"check_interval": "soon"`, wantErr: "load.check_interval: time:"},
		{name: "bad repeat window", old: `"repeat_window": "10m"`, new: `"repeat_window": "later"`, wantErr: "audit.repeat_window: time:"},
		{name: "negative repeat window", old: `"repeat_window": "10m",`, new: `"repeat_window": "-1m",`, wantErr: "audit.repeat_window must be between 0s and 24h0m0s"},
		{name: "repeat window too long", old: `"repeat_window": "10m",`, new: `"repeat_window": "25h",`, wantErr: "audit.repeat_window must be between 0s and 24h0m0s"},
		{name: "bad address", old: "\"whitelist\": [\n", new: "\"whitelist\": [{\"ip\": [\"999.1.1.1\"]},\n", wantErr: "ip[0] must be an address or a CIDR prefix"},
		{
			name:    "prefix with host bits",
			old:     "\"whitelist\": [\n      {\"user\": \"deploy\"",
			new:     "\"whitelist\": [\n      {\"ip\": [\"192.0.2.9/24\"]},\n      {\"user\": \"deploy\"",
			wantErr: "ip[0] must not contain host bits",
		},
		{
			name:    "repeated whitelist user",
			old:     "\"whitelist\": [\n      {\"user\": \"deploy\", \"ip\": [\"192.0.2.10\"]}\n    ]",
			new:     "\"whitelist\": [\n      {\"user\": \"deploy\", \"ip\": [\"192.0.2.10\"]},\n      {\"user\": \"deploy\", \"ip\": [\"192.0.2.11\"]}\n    ]",
			wantErr: `audit.whitelist[1]: user "deploy" is already listed in audit.whitelist[0]`,
		},
		{name: "bad user", old: `{"user": "deploy"`, new: `{"user": "Bad User"`, wantErr: "user must be a valid account name"},
		{
			name:    "bad telegram token",
			old:     `"bot_token": "100000001:tgTestTokenExample00000000000000001"`,
			new:     `"bot_token": "abc"`,
			wantErr: "tg-main.bot_token",
		},
		{name: "bad telegram chat", old: `"-1002003004005"`, new: `"chat"`, wantErr: "tg-main.chat_id"},
		{name: "telegram without chat", old: ",\n      \"chat_id\": \"-1002003004005\"", new: "", wantErr: "tg-main.chat_id"},
		{
			name:    "matrix scheme",
			old:     `"url": "https://matrix.example.com"`,
			new:     `"url": "ftp://matrix.example.com"`,
			wantErr: "mx-main.url scheme",
		},
		{name: "matrix room", old: `"!roomKey:matrix.example.com"`, new: `"room"`, wantErr: "mx-main.room_id"},
		{name: "matrix empty token", old: `"syt_x"`, new: `""`, wantErr: "mx-main.access_token"},
		{
			name:    "matrix without coordinates",
			old:     "\"url\": \"https://matrix.example.com\",\n      \"room_id\": \"!roomKey:matrix.example.com\",\n",
			new:     "",
			wantErr: "mx-main.url scheme",
		},
		{name: "ntfy scheme", old: `"url": "https://ntfy.example.org"`, new: `"url": "ntfy.example.org"`, wantErr: "ntfy-main.url scheme"},
		{name: "ntfy topic", old: `"alerts_example"`, new: `"alerts example"`, wantErr: "ntfy-main.topic"},
		{
			name:    "ntfy with token only",
			old:     "\"url\": \"https://ntfy.example.org\",\n      \"topic\": \"alerts_example\",\n",
			new:     "",
			wantErr: "ntfy-main.url scheme",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := writeTrustedConfig(t, mutateConfig(t, tc.old, tc.new))

			_, err := loadFromDir(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	missingMatchers := []struct {
		name string
		old  string
		new  string
	}{
		{
			name: "empty whitelist rule",
			old:  "\"whitelist\": [\n      {\"user\": \"deploy\", \"ip\": [\"192.0.2.10\"]}\n    ]",
			new:  `"whitelist": [{}]`,
		},
		{
			name: "user only whitelist rule",
			old:  `, "ip": ["192.0.2.10"]`,
			new:  "",
		},
	}
	for _, tc := range missingMatchers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := writeTrustedConfig(t, mutateConfig(t, tc.old, tc.new))
			_, err := loadFromDir(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), "at least one of ip or fingerprint is required") {
				t.Fatalf("expected missing matcher error, got %v", err)
			}
		})
	}
}

func TestLoadFileCooldown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cooldown string
		wantErr  string
		want     time.Duration
	}{
		{name: "explicit cooldown", cooldown: "3m", want: 3 * time.Minute},
		{name: "disabled cooldown", cooldown: "0s", want: 0},
		{name: "bad cooldown", cooldown: "soon", wantErr: "load.cooldown: time:"},
		{name: "negative cooldown", cooldown: "-10s", wantErr: "load.cooldown must be between 0s and 24h0m0s"},
		{name: "load cooldown above limit", cooldown: "25h", wantErr: "load.cooldown must be between 0s and 24h0m0s"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := mutateConfig(t, `"threshold": 3.5`, `"cooldown": "`+tc.cooldown+`", "threshold": 3.5`)
			dir := writeTrustedConfig(t, body)

			cfg, err := loadFromDir(t.Context(), dir)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Load.Cooldown != tc.want {
				t.Fatalf("expected cooldown %s, got %s", tc.want, cfg.Load.Cooldown)
			}
		})
	}
}

func TestLoadFileCheckInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		interval string
		wantErr  string
		want     time.Duration
	}{
		{name: "minimum allowed interval", interval: "5s", want: 5 * time.Second},
		{name: "bad interval", interval: "soon", wantErr: "load.check_interval: time:"},
		{name: "interval too long", interval: "2h", wantErr: "load.check_interval must be between 5s and 1h0m0s"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := mutateConfig(t, `"check_interval": "40s"`, `"check_interval": "`+tc.interval+`"`)
			cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Load.CheckInterval != tc.want {
				t.Fatalf("expected check_interval %s, got %s", tc.want, cfg.Load.CheckInterval)
			}
		})
	}

	tooShort := []string{"4s", "1ms", "0s", "-5s"}
	for _, raw := range tooShort {
		t.Run("below minimum "+raw, func(t *testing.T) {
			t.Parallel()

			body := mutateConfig(t, `"check_interval": "40s"`, `"check_interval": "`+raw+`"`)
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), "load.check_interval must be between 5s and 1h0m0s") {
				t.Fatalf("expected interval range error for %q, got %v", raw, err)
			}
		})
	}
}
