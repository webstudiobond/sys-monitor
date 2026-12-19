package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

type record struct {
	Cursor   string          `json:"__CURSOR"`
	Realtime string          `json:"__REALTIME_TIMESTAMP"`
	Message  json.RawMessage `json:"MESSAGE"`
}

func parseEntry(line []byte) (Entry, error) {
	var current record
	if err := json.Unmarshal(line, &current); err != nil {
		return Entry{}, fmt.Errorf("malformed journal record: %w", err)
	}
	stamp, err := strconv.ParseInt(current.Realtime, 10, 64)
	if err != nil || current.Cursor == "" {
		return Entry{}, errors.New("journal record lacks a cursor or a realtime timestamp")
	}
	message, err := decodeMessage(current.Message)
	if err != nil {
		return Entry{}, err
	}
	return Entry{Cursor: current.Cursor, At: time.UnixMicro(stamp), Message: message}, nil
}

func decodeMessage(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var binary []byte
	if err := json.Unmarshal(raw, &binary); err != nil {
		return "", fmt.Errorf("malformed MESSAGE field: %w", err)
	}
	return string(binary), nil
}
