package main

import (
	"github.com/webstudiobond/sys-monitor/internal/config"
	"github.com/webstudiobond/sys-monitor/internal/notify"
)

func buildSenders(settings *config.Config) []notify.Sender {
	client := notify.NewHTTPClient()
	senders := make([]notify.Sender, 0, len(settings.Channels))
	for i := range settings.Channels {
		ch := &settings.Channels[i]
		switch ch.Type {
		case config.ChannelTypeTelegram:
			senders = append(senders, notify.NewTelegram(client, ch.Name, ch.Telegram.BotToken, ch.Telegram.ChatID))
		case config.ChannelTypeMatrix:
			senders = append(senders, notify.NewMatrix(client, ch.Name, ch.Matrix.URL, ch.Matrix.RoomID, ch.Matrix.AccessToken))
		case config.ChannelTypeNtfy:
			senders = append(senders, notify.NewNtfy(client, ch.Name, ch.Ntfy.URL, ch.Ntfy.Topic, ch.Ntfy.Token))
		}
	}
	return senders
}

func buildRouting(cfg *config.RoutingConfig) notify.Routing {
	routing := notify.Routing{Default: convertRouteRule(cfg.Default)}
	byCategory := make(map[notify.Category]*notify.Route, 9)
	for _, item := range []struct {
		rule     *config.RouteRule
		category notify.Category
	}{
		{category: notify.CategoryAudit, rule: cfg.Audit},
		{category: notify.CategoryLoad, rule: cfg.Load},
		{category: notify.CategoryDisk, rule: cfg.Disk},
		{category: notify.CategoryUnits, rule: cfg.Units},
		{category: notify.CategoryOOM, rule: cfg.OOM},
		{category: notify.CategoryStorage, rule: cfg.Storage},
		{category: notify.CategoryReboot, rule: cfg.Reboot},
		{category: notify.CategoryNTP, rule: cfg.NTP},
		{category: notify.CategoryHealthcheck, rule: cfg.Healthcheck},
	} {
		if converted := convertRouteRule(item.rule); converted != nil {
			byCategory[item.category] = converted
		}
	}
	if routing.Default != nil && routing.Default.Escalate != nil {
		for _, oneShot := range []notify.Category{notify.CategoryReboot, notify.CategoryHealthcheck} {
			if _, exists := byCategory[oneShot]; !exists {
				byCategory[oneShot] = &notify.Route{
					Channels: routing.Default.Channels,
					Fallback: routing.Default.Fallback,
				}
			}
		}
	}
	if len(byCategory) > 0 {
		routing.ByCategory = byCategory
	}
	return routing
}

func convertRouteRule(rule *config.RouteRule) *notify.Route {
	if rule == nil {
		return nil
	}
	out := &notify.Route{
		Channels: rule.Channels,
		Fallback: rule.Fallback,
	}
	if rule.Escalate != nil {
		out.Escalate = &notify.Escalation{
			Channels: rule.Escalate.Channels,
			Window:   rule.Escalate.Window,
			After:    rule.Escalate.After,
		}
	}
	return out
}
