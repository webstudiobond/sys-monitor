package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildMultipleNamedChannelsOfSameType(t *testing.T) {
	t.Parallel()

	body := `{
  "server_name": "edge.example.com",
  "load": {"threshold": 4},
  "channels": {
    "ntfy-ssh": {"type": "ntfy", "url": "https://ntfy.example.org", "topic": "ssh_topic"},
    "ntfy-load": {"type": "ntfy", "url": "https://ntfy.example.org", "topic": "load_topic"},
    "mx-ops": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!ops:example.com", "access_token": "syt_ops"},
    "mx-sec": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!sec:example.com", "access_token": "syt_sec"},
    "mx-clock": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!clock:example.com", "access_token": "syt_clock"},
    "tg-oncall": {"type": "telegram", "bot_token": "100000001:tgTestTokenExample00000000000000001", "chat_id": "-1001"}
  },
  "routing": {
    "default": {
      "channels": ["ntfy-load"],
      "escalate": {"after": 2, "window": "15m", "channels": ["mx-ops"]},
      "fallback": ["tg-oncall"]
    },
    "audit": {
      "channels": ["ntfy-ssh", "mx-sec"],
      "fallback": ["tg-oncall"]
    },
    "load": {
      "channels": ["ntfy-load"]
    },
    "disk": {
      "channels": ["ntfy-load"],
      "fallback": ["tg-oncall"]
    },
    "units": {
      "channels": ["ntfy-load"],
      "escalate": {"after": 2, "window": "10m", "channels": ["mx-ops"]},
      "fallback": ["tg-oncall"]
    },
    "oom": {
      "channels": ["ntfy-load"]
    },
    "reboot": {
      "channels": ["mx-sec"],
      "fallback": ["tg-oncall"]
    },
    "storage": {
      "channels": ["mx-ops"],
      "escalate": {"after": 3, "window": "20m", "channels": ["ntfy-ssh"]},
      "fallback": ["tg-oncall"]
    },
    "ntp": {
      "channels": ["mx-clock"],
      "escalate": {"after": 2, "window": "6h", "channels": ["mx-ops"]}
    },
    "healthcheck": {
      "channels": ["tg-oncall"]
    }
  }
}`
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gotNames := make([]string, 0, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		gotNames = append(gotNames, ch.Name)
	}
	wantNames := []string{"mx-clock", "mx-ops", "mx-sec", "ntfy-load", "ntfy-ssh", "tg-oncall"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("expected sorted channels %q, got %q", wantNames, gotNames)
	}
	assertEscalation(t, "default", cfg.Routing.Default, 2, 15*time.Minute)
	assertRouteChannels(t, "audit", cfg.Routing.Audit, []string{"ntfy-ssh", "mx-sec"})
	assertRouteChannels(t, "oom", cfg.Routing.OOM, []string{"ntfy-load"})
	assertRouteChannels(t, "storage", cfg.Routing.Storage, []string{"mx-ops"})
	assertRouteChannels(t, "ntp", cfg.Routing.NTP, []string{"mx-clock"})
	assertEscalation(t, "storage", cfg.Routing.Storage, 3, 20*time.Minute)
	assertEscalation(t, "ntp", cfg.Routing.NTP, 2, 6*time.Hour)
	others := map[string]*RouteRule{
		"load":        cfg.Routing.Load,
		"disk":        cfg.Routing.Disk,
		"units":       cfg.Routing.Units,
		"reboot":      cfg.Routing.Reboot,
		"healthcheck": cfg.Routing.Healthcheck,
	}
	for name, rule := range others {
		if rule == nil {
			t.Fatalf("expected a %s route: %+v", name, cfg.Routing)
		}
	}
}

func assertEscalation(t *testing.T, name string, rule *RouteRule, after int, window time.Duration) {
	t.Helper()

	if rule == nil || rule.Escalate == nil || rule.Escalate.After != after || rule.Escalate.Window != window {
		t.Fatalf("expected %s alerts to escalate after %d alerts within %s, got %+v", name, after, window, rule)
	}
}

func assertRouteChannels(t *testing.T, name string, rule *RouteRule, want []string) {
	t.Helper()

	if rule == nil || !slices.Equal(rule.Channels, want) {
		t.Fatalf("unexpected %s routing channels %q: %+v", name, want, rule)
	}
}

func TestChannelsRejectsInvalidDefinitions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		channels string
		wantErr  string
	}{
		{
			name:     "invalid channel name",
			channels: `"bad name": {"type": "ntfy", "url": "https://ntfy.example.net", "topic": "t1"}`,
			wantErr:  "channels.bad name: name must match",
		},
		{
			name:     "broken channel json",
			channels: `"c1": "not-an-object"`,
			wantErr:  "decode type",
		},
		{
			name:     "unknown channel type",
			channels: `"c1": {"type": "slack"}`,
			wantErr:  "must be telegram, matrix, or ntfy",
		},
		{
			name:     "cross type field rejected",
			channels: `"c1": {"type": "ntfy", "url": "https://ntfy.example.net", "topic": "t1", "chat_id": "42"}`,
			wantErr:  `unknown field "chat_id"`,
		},
		{
			name:     "matrix rejects cross type field",
			channels: `"c1": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!room:matrix.example.com", "access_token": "syt_x", "topic": "x"}`,
			wantErr:  `unknown field "topic"`,
		},
		{
			name:     "ntfy topic exceeds max length",
			channels: `"c1": {"type": "ntfy", "url": "https://ntfy.example.net", "topic": "` + strings.Repeat("t", maxNtfyTopicLength+1) + `"}`,
			wantErr:  "channels.c1.topic must not exceed 64 characters",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := `{"server_name": "route-test", "load": {"threshold": 2}, "channels": {` + tc.channels + `}}`
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestRoutingRejectsInvalidRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		routing string
		wantErr string
	}{
		{
			name:    "empty primary channels",
			routing: `"default": {"channels": []}`,
			wantErr: "routing.default.channels must contain at least one channel",
		},
		{
			name:    "unknown channel reference",
			routing: `"audit": {"channels": ["missing"]}`,
			wantErr: `unknown channel "missing"`,
		},
		{
			name:    "duplicate channel in list",
			routing: `"load": {"channels": ["ch-a", "ch-a"]}`,
			wantErr: `duplicate channel "ch-a"`,
		},
		{
			name:    "fallback duplicates primary",
			routing: `"default": {"channels": ["ch-a"], "fallback": ["ch-a"]}`,
			wantErr: `fallback channel "ch-a" duplicates channels`,
		},
		{
			name:    "fallback duplicates escalation",
			routing: `"default": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "5m", "channels": ["ch-b"]}, "fallback": ["ch-b"]}`,
			wantErr: `fallback channel "ch-b" duplicates escalate.channels`,
		},
		{
			name:    "unknown channel in fallback",
			routing: `"default": {"channels": ["ch-a"], "fallback": ["missing-fallback-channel"]}`,
			wantErr: `unknown channel "missing-fallback-channel"`,
		},
		{
			name:    "escalation on healthcheck rejected",
			routing: `"healthcheck": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "5m", "channels": ["ch-b"]}}`,
			wantErr: "routing.healthcheck.escalate is not supported",
		},
		{
			name:    "escalation on reboot rejected",
			routing: `"reboot": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "5m", "channels": ["ch-b"]}}`,
			wantErr: "routing.reboot.escalate is not supported for one-shot reboot reports",
		},
		{
			name:    "escalation after below two",
			routing: `"audit": {"channels": ["ch-a"], "escalate": {"after": 1, "window": "5m", "channels": ["ch-b"]}}`,
			wantErr: "routing.audit.escalate.after must be between 2 and 100",
		},
		{
			name:    "escalation after above limit",
			routing: `"audit": {"channels": ["ch-a"], "escalate": {"after": 101, "window": "5m", "channels": ["ch-b"]}}`,
			wantErr: "routing.audit.escalate.after must be between 2 and 100",
		},
		{
			name:    "escalation bad window",
			routing: `"default": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "later", "channels": ["ch-b"]}}`,
			wantErr: "routing.default.escalate.window:",
		},
		{
			name:    "escalation zero window",
			routing: `"default": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "0s", "channels": ["ch-b"]}}`,
			wantErr: "routing.default.escalate.window must be positive and at most 24h0m0s",
		},
		{
			name:    "escalation window above limit",
			routing: `"default": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "25h", "channels": ["ch-b"]}}`,
			wantErr: "routing.default.escalate.window must be positive and at most 24h0m0s",
		},
		{
			name:    "escalation duplicates primary channel",
			routing: `"load": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "5m", "channels": ["ch-a"]}}`,
			wantErr: "already in primary channels",
		},
		{
			name:    "empty escalation channels",
			routing: `"default": {"channels": ["ch-a"], "escalate": {"after": 2, "window": "5m", "channels": []}}`,
			wantErr: "routing.default.escalate.channels must contain at least one channel",
		},
		{
			name:    "unknown channel in units routing",
			routing: `"units": {"channels": ["missing-unit-channel"]}`,
			wantErr: `unknown channel "missing-unit-channel"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := `{"server_name": "route-test", "load": {"threshold": 2}, ` +
				`"channels": {"ch-a": {"type": "ntfy", "url": "https://ntfy.example.org", "topic": "ta"}, ` +
				`"ch-b": {"type": "ntfy", "url": "https://ntfy.example.org", "topic": "tb"}}, ` +
				`"routing": {` + tc.routing + `}}`
			_, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestChannelSecurityOptionsAndStrictTokens(t *testing.T) {
	t.Parallel()

	body := `{
  "server_name": "sec.example.com",
  "load": {"threshold": 2},
  "channels": {
    "mx-tuwunel": {"type": "matrix", "url": "https://tuwunel.example.org", "room_id": "!ops:example.org", "access_token": "Aa00Aa00Aa00Aa00Aa00Aa00Aa00Aa00"},
    "mx-lan": {"type": "matrix", "url": "http://192.0.2.20:8008", "room_id": "!lan:example.net", "access_token": "mat_lanToken_1", "allow_insecure_http": true},
    "ntfy-lan": {"type": "ntfy", "url": "http://ntfy-int.example.org:8080", "topic": "alerts", "allow_insecure_http": true}
  }
}`
	cfg, err := loadFromDir(t.Context(), writeTrustedConfig(t, body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Channels) != 3 || !cfg.Channels[0].Matrix.AllowInsecureHTTP || !cfg.Channels[2].Ntfy.AllowInsecureHTTP {
		t.Fatalf("expected allow_insecure_http flags to be preserved, got %+v", cfg.Channels)
	}

	invalid := []struct {
		name    string
		channel string
		wantErr string
	}{
		{
			name:    "telegram rejects allow_insecure_http unknown field",
			channel: `"tg": {"type": "telegram", "bot_token": "100000001:tgTestTokenExample00000000000000001", "chat_id": "-1001", "allow_insecure_http": true}`,
			wantErr: `unknown field "allow_insecure_http"`,
		},
		{
			name:    "telegram rejects zero chat_id",
			channel: `"tg": {"type": "telegram", "bot_token": "100000001:tgTestTokenExample00000000000000001", "chat_id": "0"}`,
			wantErr: "chat_id must not be zero",
		},
		{
			name:    "telegram rejects bot_token with trailing space",
			channel: `"tg": {"type": "telegram", "bot_token": "100000001:tgTestTokenExample00000000000000001 ", "chat_id": "42"}`,
			wantErr: "bot_token format is invalid",
		},
		{
			name:    "telegram rejects short bot_token secret",
			channel: `"tg": {"type": "telegram", "bot_token": "100000001:too_short", "chat_id": "42"}`,
			wantErr: "bot_token format is invalid",
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			doc := `{"server_name": "sec-reject", "load": {"threshold": 2}, "channels": {` + tc.channel + `}}`
			_, loadErr := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if loadErr == nil || !strings.Contains(loadErr.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, loadErr)
			}
		})
	}

	httpRejected := []struct {
		name    string
		channel string
	}{
		{
			name:    "matrix",
			channel: `"mx": {"type": "matrix", "url": "http://matrix.example.org", "room_id": "!r:example.org", "access_token": "syt_abc"}`,
		},
		{
			name:    "ntfy",
			channel: `"nt": {"type": "ntfy", "url": "http://ntfy.example.com", "topic": "t1"}`,
		},
	}
	for _, tc := range httpRejected {
		t.Run("non-loopback http rejected for "+tc.name, func(t *testing.T) {
			t.Parallel()

			doc := `{"server_name": "sec-http", "load": {"threshold": 2}, "channels": {` + tc.channel + `}}`
			_, loadErr := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if loadErr == nil || !strings.Contains(loadErr.Error(), "must use https for non-loopback hosts") {
				t.Fatalf("expected HTTPS enforcement error, got %v", loadErr)
			}
		})
	}

	badSecretChars := []struct {
		name    string
		channel string
	}{
		{
			name:    "matrix access_token control char",
			channel: `"mx": {"type": "matrix", "url": "https://matrix.example.org", "room_id": "!r:example.org", "access_token": "syt_abc\ndef"}`,
		},
		{
			name:    "ntfy token trailing space",
			channel: `"nt": {"type": "ntfy", "url": "https://ntfy.example.com", "topic": "t1", "token": "tk_abc "}`,
		},
	}
	for _, tc := range badSecretChars {
		t.Run("bad secret chars for "+tc.name, func(t *testing.T) {
			t.Parallel()

			doc := `{"server_name": "sec-chars", "load": {"threshold": 2}, "channels": {` + tc.channel + `}}`
			_, loadErr := loadFromDir(t.Context(), writeTrustedConfig(t, doc))
			if loadErr == nil || !strings.Contains(loadErr.Error(), "whitespace, control, or non-ASCII") {
				t.Fatalf("expected invalid character error, got %v", loadErr)
			}
		})
	}
}
