package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf16"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	telegramAPI             = "https://api.telegram.org"
	telegramMaxUTF16        = 4000
	telegramMaxTitleUTF16   = 256
	telegramTruncatedSuffix = "\n...(truncated)"
	telegramTitleEllipsis   = "..."
)

type telegramText struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode"`
}

type telegramResponse struct {
	Description string `json:"description"`
	OK          bool   `json:"ok"`
}

// Telegram delivers messages through the Telegram Bot API.
type Telegram struct {
	transport *transport
	name      string
	apiBase   string
	botToken  string
	chatID    string
}

// NewTelegram creates a Telegram sender that posts into chatID as the bot identified by botToken.
func NewTelegram(client *http.Client, name, botToken, chatID string) *Telegram {
	return newTelegram(client, name, telegramAPI, botToken, chatID)
}

func newTelegram(client *http.Client, name, apiBase, botToken, chatID string) *Telegram {
	if name == "" {
		name = "telegram"
	}
	return &Telegram{transport: newTransport(client), name: name, apiBase: strings.TrimRight(apiBase, "/"), botToken: botToken, chatID: chatID}
}

// Name returns the channel identifier.
func (t *Telegram) Name() string {
	return t.name
}

// Send posts the message text. The bot token is part of every request URL and the HTTP client
// quotes that URL in its errors, so the token is masked here to keep it out of the journal.
func (t *Telegram) Send(ctx context.Context, msg Message) error {
	return redact(t.botToken, t.sendText(ctx, msg))
}

func formatTelegram(msg Message) string {
	title := msg.Title
	if utf16Len(title) > telegramMaxTitleUTF16 {
		limit := max(telegramMaxTitleUTF16-utf16Len(telegramTitleEllipsis), 0)
		title = truncateUTF16(title, limit) + telegramTitleEllipsis
	}
	bodyLimit := max(telegramMaxUTF16-utf16Len(title)-2, 0)
	body := msg.Body
	if utf16Len(body) > bodyLimit {
		limit := max(bodyLimit-utf16Len(telegramTruncatedSuffix), 0)
		body = truncateUTF16(body, limit) + telegramTruncatedSuffix
	}
	return "<b>" + html.EscapeString(title) + "</b>\n\n" + html.EscapeString(body)
}

func runeUTF16Units(r rune) int {
	n := utf16.RuneLen(r)
	if n < 0 {
		return 1
	}
	return n
}

func utf16Len(value string) int {
	units := 0
	for _, r := range value {
		units += runeUTF16Units(r)
	}
	return units
}

func truncateUTF16(value string, maxUnits int) string {
	if maxUnits <= 0 {
		return ""
	}
	units := 0
	for i, r := range value {
		n := runeUTF16Units(r)
		if units+n > maxUnits {
			return value[:i]
		}
		units += n
	}
	return value
}

func (t *Telegram) sendText(ctx context.Context, msg Message) error {
	raw, err := marshalJSON(telegramText{
		ChatID:    t.chatID,
		Text:      formatTelegram(msg),
		ParseMode: "HTML",
	})
	if err != nil {
		return fmt.Errorf("marshal telegram payload: %w", err)
	}

	body, err := t.transport.exchange(ctx, func() (*http.Request, error) {
		return newJSONRequest(ctx, t.endpoint("sendMessage"), "telegram message", raw)
	})
	if err != nil {
		return err
	}
	return validateTelegramResponse(body)
}

func validateTelegramResponse(body []byte) error {
	var reply telegramResponse
	if err := json.Unmarshal(body, &reply); err != nil {
		return fmt.Errorf("decode telegram response: %w", err)
	}
	if reply.OK {
		return nil
	}
	detail := printable.Clip(strings.TrimSpace(reply.Description), maxErrorResponseBody)
	if detail == "" {
		detail = "unknown error"
	}
	return fmt.Errorf("telegram api rejected message: %s", detail)
}

func (t *Telegram) endpoint(apiMethod string) string {
	return t.apiBase + "/bot" + url.PathEscape(t.botToken) + "/" + url.PathEscape(apiMethod)
}
