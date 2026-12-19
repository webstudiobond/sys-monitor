package journal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseEntry(t *testing.T) {
	t.Parallel()

	at := time.UnixMicro(1700000000000000)
	tests := []struct {
		name    string
		line    string
		want    Entry
		wantErr string
	}{
		{
			name: "text message",
			line: `{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"Accepted publickey for root","_BOOT_ID":"b"}`,
			want: Entry{Cursor: "s=1;i=2", At: at, Message: "Accepted publickey for root"},
		},
		{
			name: "binary message",
			line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":[65,66,255]}`,
			want: Entry{Cursor: "s=1", At: at, Message: "AB\xff"},
		},
		{
			name: "oversized message",
			line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":null}`,
			want: Entry{Cursor: "s=1", At: at},
		},
		{name: "missing cursor", line: `{"__REALTIME_TIMESTAMP":"1700000000000000","MESSAGE":"x"}`, wantErr: "lacks a cursor"},
		{name: "bad timestamp", line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"now","MESSAGE":"x"}`, wantErr: "lacks a cursor"},
		{name: "broken message", line: `{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1","MESSAGE":[1,"x"]}`, wantErr: "malformed MESSAGE"},
		{name: "not json", line: "not json", wantErr: "malformed journal record"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseEntry([]byte(tc.line))
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			case err != nil:
				t.Fatalf("unexpected error: %v", err)
			case got != tc.want:
				t.Fatalf("expected %+v, got %+v", tc.want, got)
			}
		})
	}
}

func TestDecodeMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		want    string
		raw     json.RawMessage
		wantErr bool
	}{
		{name: "absent", raw: nil},
		{name: "null", raw: json.RawMessage(`null`)},
		{name: "text", raw: json.RawMessage(`"text"`), want: "text"},
		{name: "number", raw: json.RawMessage(`7`), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeMessage(tc.raw)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("expected %q, %v, got %q, %v", tc.want, tc.wantErr, got, err)
			}
		})
	}
}
