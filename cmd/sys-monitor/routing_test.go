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
		Healthcheck: &config.RouteRule{Channels: []string{"tg-backup"}},
	}
	got := buildRouting(cfg)
	if got.Default == nil || got.Default.Escalate == nil || got.Default.Escalate.After != 2 || !slices.Equal(got.Default.Fallback, []string{"tg-fallback"}) {
		t.Fatalf("unexpected default route: %+v", got.Default)
	}
	storage := got.ByCategory[notify.CategoryStorage]
	if storage == nil || storage.Escalate == nil || storage.Escalate.After != 3 || storage.Escalate.Window != time.Hour {
		t.Fatalf("expected storage alerts to keep their escalation: %+v", storage)
	}
	for _, category := range []notify.Category{notify.CategoryAudit, notify.CategoryDisk, notify.CategoryHealthcheck, notify.CategoryOOM, notify.CategoryReboot} {
		if got.ByCategory[category] == nil {
			t.Fatalf("expected a route for %s alerts: %+v", category, got.ByCategory)
		}
	}
	if got.ByCategory[notify.CategoryLoad] != nil || len(got.ByCategory) != 6 {
		t.Fatalf("expected only the configured categories to be routed: %+v", got.ByCategory)
	}
}

func TestBuildRoutingWithoutRulesFallsBackToEveryChannel(t *testing.T) {
	t.Parallel()

	got := buildRouting(config.RoutingConfig{})
	if got.Default != nil || got.ByCategory != nil {
		t.Fatalf("expected no routes without rules, got %+v", got)
	}
}
