package main

import (
	"slices"
	"testing"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func senderNames(senders []notify.Sender) []string {
	names := make([]string, 0, len(senders))
	for _, sender := range senders {
		names = append(names, sender.Name())
	}
	return names
}

func TestBuildSendersFollowsConfiguredChannels(t *testing.T) {
	t.Parallel()

	all := &config.Config{
		Channels: []config.ChannelConfig{
			{Name: "mx-ops-1", Type: config.ChannelTypeMatrix, Matrix: config.MatrixConfig{URL: "https://matrix-1.example.com", RoomID: "!room:example.com", AccessToken: "syt_x"}},
			{Name: "ntfy-load-1", Type: config.ChannelTypeNtfy, Ntfy: config.NtfyConfig{URL: "https://ntfy-1.example.org", Topic: "load_alerts"}},
			{Name: "ntfy-ssh-1", Type: config.ChannelTypeNtfy, Ntfy: config.NtfyConfig{URL: "https://ntfy-2.example.org", Topic: "ssh_alerts"}},
			{Name: "tg-fb-1", Type: config.ChannelTypeTelegram, Telegram: config.TelegramConfig{BotToken: lowEntropyToken, ChatID: "-1001"}},
		},
	}
	if got := senderNames(buildSenders(all)); !slices.Equal(got, []string{"mx-ops-1", "ntfy-load-1", "ntfy-ssh-1", "tg-fb-1"}) {
		t.Fatalf("expected every configured channel in order, got %q", got)
	}
	if got := buildSenders(&config.Config{}); len(got) != 0 {
		t.Fatalf("expected no sender without channels, got %q", senderNames(got))
	}
}

func TestBuildRoutingConvertsRules(t *testing.T) {
	t.Parallel()

	cfg := config.RoutingConfig{
		Default: &config.RouteRule{
			Channels: []string{"ntfy-load"},
			Escalate: &config.EscalationRule{After: 2, Window: 15 * time.Minute, Channels: []string{"mx-ops"}},
			Fallback: []string{"tg-fallback"},
		},
		Audit:       &config.RouteRule{Channels: []string{"ntfy-ssh"}},
		Disk:        &config.RouteRule{Channels: []string{"ntfy-disk"}},
		OOM:         &config.RouteRule{Channels: []string{"ntfy-oom"}},
		Storage:     &config.RouteRule{Channels: []string{"ntfy-storage"}, Escalate: &config.EscalationRule{After: 3, Window: time.Hour, Channels: []string{"mx-ops"}}},
		Reboot:      &config.RouteRule{Channels: []string{"ntfy-reboot"}},
		NTP:         &config.RouteRule{Channels: []string{"ntfy-ntp"}, Escalate: &config.EscalationRule{After: 2, Window: 12 * time.Hour, Channels: []string{"mx-ntp"}}},
		Healthcheck: &config.RouteRule{Channels: []string{"tg-backup"}},
	}
	got := buildRouting(&cfg)
	if got.Default == nil || got.Default.Escalate == nil || got.Default.Escalate.After != 2 || !slices.Equal(got.Default.Fallback, []string{"tg-fallback"}) {
		t.Fatalf("unexpected default route: %+v", got.Default)
	}
	assertEscalation(t, got.ByCategory[notify.CategoryStorage], 3, time.Hour, "storage")
	assertEscalation(t, got.ByCategory[notify.CategoryNTP], 2, 12*time.Hour, "clock")
	for _, category := range []notify.Category{notify.CategoryAudit, notify.CategoryDisk, notify.CategoryHealthcheck, notify.CategoryOOM, notify.CategoryReboot} {
		if got.ByCategory[category] == nil {
			t.Fatalf("expected a route for %s alerts: %+v", category, got.ByCategory)
		}
	}
	if got.ByCategory[notify.CategoryLoad] != nil || len(got.ByCategory) != 7 {
		t.Fatalf("expected only the configured categories to be routed: %+v", got.ByCategory)
	}
}

func assertEscalation(t *testing.T, route *notify.Route, after int, window time.Duration, label string) {
	t.Helper()

	if route == nil || route.Escalate == nil || route.Escalate.After != after || route.Escalate.Window != window {
		t.Fatalf("expected %s alerts to keep their escalation: %+v", label, route)
	}
}

func TestBuildRoutingStripsDefaultEscalationForOneShotCategories(t *testing.T) {
	t.Parallel()

	cfg := config.RoutingConfig{
		Default: &config.RouteRule{
			Channels: []string{"ntfy-load"},
			Escalate: &config.EscalationRule{After: 2, Window: 15 * time.Minute, Channels: []string{"mx-page"}},
			Fallback: []string{"tg-backup"},
		},
	}
	got := buildRouting(&cfg)
	if got.Default == nil || got.Default.Escalate == nil {
		t.Fatalf("expected default route to keep escalation, got %+v", got.Default)
	}
	for _, category := range []notify.Category{notify.CategoryReboot, notify.CategoryHealthcheck} {
		route := got.ByCategory[category]
		if route == nil || route.Escalate != nil || !slices.Equal(route.Channels, cfg.Default.Channels) || !slices.Equal(route.Fallback, cfg.Default.Fallback) {
			t.Fatalf("expected %s to inherit default channels and fallback without escalation, got %+v", category, route)
		}
	}
	if len(got.ByCategory) != 2 {
		t.Fatalf("expected only one-shot categories to be synthesized, got %+v", got.ByCategory)
	}
}

func TestBuildRoutingWithoutRulesFallsBackToEveryChannel(t *testing.T) {
	t.Parallel()

	got := buildRouting(&config.RoutingConfig{})
	if got.Default != nil || got.ByCategory != nil {
		t.Fatalf("expected no routes without rules, got %+v", got)
	}
}
