package notify

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// Ntfy publishes messages to a topic of an ntfy server.
type Ntfy struct {
	transport *transport
	name      string
	baseURL   string
	topic     string
	token     string
}

// NewNtfy creates an ntfy sender for baseURL and topic that authenticates with token when it is set.
func NewNtfy(client *http.Client, name, baseURL, topic, token string) *Ntfy {
	if name == "" {
		name = "ntfy"
	}
	return &Ntfy{
		transport: newTransport(client),
		name:      name,
		baseURL:   strings.TrimRight(baseURL, "/"),
		topic:     topic,
		token:     token,
	}
}

// Name returns the channel identifier.
func (n *Ntfy) Name() string {
	return n.name
}

// Send publishes the message text to the configured topic. The access token travels in a header and
// is masked in errors like the credential of every sender.
func (n *Ntfy) Send(ctx context.Context, msg Message) error {
	return redact(n.token, n.sendText(ctx, msg))
}

func (n *Ntfy) sendText(ctx context.Context, msg Message) error {
	_, err := n.transport.exchange(ctx, func() (*http.Request, error) {
		req, reqErr := newUploadRequest(ctx, http.MethodPost, n.topicURL(), "text/plain; charset=utf-8", "ntfy message", strings.NewReader(msg.Body))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Title", encodeHeader(msg.Title))
		n.authorize(req)
		return req, nil
	})
	return err
}

func encodeHeader(value string) string {
	encoded := mime.BEncoding.Encode("utf-8", value)
	return strings.ReplaceAll(encoded, "\r\n ", " ")
}

func (n *Ntfy) topicURL() string {
	return n.baseURL + "/" + url.PathEscape(n.topic)
}

func (n *Ntfy) authorize(req *http.Request) {
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
}
