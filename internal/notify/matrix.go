package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
)

type matrixText struct {
	MsgType       string `json:"msgtype"`
	Body          string `json:"body"`
	Format        string `json:"format"`
	FormattedBody string `json:"formatted_body"`
}

// Matrix delivers messages to a homeserver room through the client-server API.
type Matrix struct {
	transport   *transport
	name        string
	baseURL     string
	roomID      string
	accessToken string
}

// NewMatrix creates a Matrix sender for baseURL, roomID, and accessToken.
func NewMatrix(client *http.Client, name, baseURL, roomID, accessToken string) *Matrix {
	if name == "" {
		name = "matrix"
	}
	return &Matrix{
		transport:   newTransport(client),
		name:        name,
		baseURL:     strings.TrimRight(baseURL, "/"),
		roomID:      roomID,
		accessToken: accessToken,
	}
}

// Name returns the channel identifier.
func (m *Matrix) Name() string {
	return m.name
}

// Send posts the message text to the configured room. The access token travels in a header and is
// masked in errors like the credential of every sender.
func (m *Matrix) Send(ctx context.Context, msg Message) error {
	return redact(m.accessToken, m.sendText(ctx, msg))
}

func (m *Matrix) sendText(ctx context.Context, msg Message) error {
	payload := matrixText{
		MsgType:       "m.text",
		Body:          msg.Title + "\n\n" + msg.Body,
		Format:        "org.matrix.custom.html",
		FormattedBody: "<strong>" + html.EscapeString(msg.Title) + "</strong><br><br>" + strings.ReplaceAll(html.EscapeString(msg.Body), "\n", "<br>"),
	}
	raw, err := marshalJSON(payload)
	if err != nil {
		return fmt.Errorf("marshal matrix message: %w", err)
	}

	txnID := m.transactionID(msg.ID)
	_, err = m.transport.exchange(ctx, func() (*http.Request, error) {
		return m.eventRequest(ctx, http.MethodPut, txnID, raw)
	})
	return err
}

func (m *Matrix) transactionID(messageID string) string {
	if messageID == "" {
		messageID = rand.Text()
	}
	return m.name + "_" + messageID
}

func (m *Matrix) eventRequest(ctx context.Context, method, txnID string, payload []byte) (*http.Request, error) {
	endpoint := m.baseURL + "/_matrix/client/v3/rooms/" + url.PathEscape(m.roomID) + "/send/m.room.message/" + url.PathEscape(txnID)
	req, err := newUploadRequest(ctx, method, endpoint, "application/json", "matrix event", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.accessToken)
	return req, nil
}
