package config

import (
	"net/url"
	"strings"
	"testing"
)

func credentialsURL() string {
	parsed := &url.URL{
		Scheme: "https",
		User:   url.UserPassword("bot", "hunter2"),
		Host:   "matrix.example.com",
	}
	return parsed.String()
}

func TestValidateURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw               string
		name              string
		wantErr           string
		allowInsecureHTTP bool
	}{
		{name: "https domain", raw: "https://matrix.example.com"},
		{name: "https with port and path", raw: "https://ntfy.example.org:8443/topic-root"},
		{name: "ipv4 host with port", raw: "https://192.0.2.10:8448"},
		{name: "ipv6 host with port", raw: "https://[2001:db8::1]:8448"},
		{name: "bracketed ipv6 without port", raw: "https://[2001:db8::2]"},
		{name: "http localhost", raw: "http://localhost"},
		{name: "http localhost trailing dot", raw: "http://localhost.:8080"},
		{name: "http ipv4 loopback", raw: "http://127.0.0.1:8080"},
		{name: "http ipv4 loopback alt", raw: "http://127.0.0.2:8008"},
		{name: "http ipv6 loopback", raw: "http://[::1]:8080"},
		{name: "http mapped ipv4 loopback", raw: "http://[::ffff:127.0.0.1]:8080"},
		{name: "http domain with explicit override", raw: "http://ntfy.example.net:8080/topic-root", allowInsecureHTTP: true},
		{name: "http ipv4 with explicit override", raw: "http://192.0.2.10:8080", allowInsecureHTTP: true},
		{name: "http ipv6 with explicit override", raw: "http://[2001:db8::1]:8080", allowInsecureHTTP: true},
		{name: "trailing dot", raw: "https://matrix.example.net."},
		{name: "missing scheme", raw: "matrix.example.com", wantErr: "scheme must be http or https"},
		{name: "unsupported scheme", raw: "ftp://matrix.example.com", wantErr: "scheme must be http or https"},
		{name: "missing host", raw: "https://", wantErr: "host is missing"},
		{name: "embedded credentials", raw: credentialsURL(), wantErr: "must not embed credentials"},
		{name: "label starts with hyphen", raw: "https://-bad.example.com", wantErr: "cannot start or end with hyphen"},
		{name: "numeric top level domain", raw: "https://matrix.example.123", wantErr: "purely numeric"},
		{name: "underscore in host", raw: "https://matrix_example.com", wantErr: "invalid character in domain label"},
		{name: "space in host", raw: "https://ma trix.example.com", wantErr: "is not a valid URL"},
		{name: "signed port", raw: "https://matrix.example.com:+80", wantErr: "is not a valid URL"},
		{name: "domain too long", raw: "https://" + strings.Repeat("a", 250) + ".example.com", wantErr: "domain length must be between 1 and 253"},
		{name: "label too long", raw: "https://" + strings.Repeat("a", 64) + ".example.com", wantErr: "domain label length must be between 1 and 63"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateURL("url", tc.raw, tc.allowInsecureHTTP)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected %q to be accepted, got %v", tc.raw, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	nonLoopbackHTTP := []struct {
		name string
		raw  string
	}{
		{name: "domain", raw: "http://ntfy.example.org:8080/topic-root"},
		{name: "ipv4", raw: "http://192.0.2.10:8080"},
		{name: "ipv6", raw: "http://[2001:db8::1]:8080"},
	}
	for _, tc := range nonLoopbackHTTP {
		t.Run("non-loopback http "+tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateURL("url", tc.raw, false)
			if err == nil || !strings.Contains(err.Error(), "must use https for non-loopback hosts") {
				t.Fatalf("expected HTTPS enforcement error, got %v", err)
			}
		})
	}

	singleLabel := []struct {
		name              string
		raw               string
		allowInsecureHTTP bool
	}{
		{name: "https single label", raw: "https://ntfy"},
		{name: "single label trailing dot", raw: "https://matrix."},
		{name: "http single label with override", raw: "http://ntfy:8080", allowInsecureHTTP: true},
	}
	for _, tc := range singleLabel {
		t.Run("single-label "+tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateURL("url", tc.raw, tc.allowInsecureHTTP)
			if err == nil || !strings.Contains(err.Error(), "domain must contain a dot") {
				t.Fatalf("expected FQDN dot error, got %v", err)
			}
		})
	}
}

func TestValidateURLRejectsMalformedInputs(t *testing.T) {
	t.Parallel()

	queryOrFragment := []struct {
		name string
		raw  string
	}{
		{name: "query", raw: "https://matrix.example.com/?token=abc"},
		{name: "empty query", raw: "https://matrix.example.com/?"},
		{name: "fragment", raw: "https://matrix.example.com/#room"},
		{name: "empty fragment", raw: "https://matrix.example.com/#"},
	}
	for _, tc := range queryOrFragment {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateURL("url", tc.raw, false)
			if err == nil || !strings.Contains(err.Error(), "must not contain a query or a fragment") {
				t.Fatalf("expected query/fragment error for %q, got %v", tc.raw, err)
			}
		})
	}

	invalidPorts := []struct {
		name string
		raw  string
	}{
		{name: "port out of range", raw: "https://matrix.example.com:99999"},
		{name: "empty port", raw: "https://matrix.example.com:"},
		{name: "leading zero port", raw: "https://matrix.example.com:080"},
	}
	for _, tc := range invalidPorts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateURL("url", tc.raw, false)
			if err == nil || !strings.Contains(err.Error(), "port must be between 1 and 65535") {
				t.Fatalf("expected port range error for %q, got %v", tc.raw, err)
			}
		})
	}

	zonedHosts := []struct {
		check func(string) error
		name  string
		raw   string
	}{
		{name: "url ipv6 zone with port", raw: "https://[fe80::1%25eth0]:8448", check: func(raw string) error { return validateURL("url", raw, false) }},
		{name: "url bracketed ipv6 zone without port", raw: "https://[fe80::1%25eth0]", check: func(raw string) error { return validateURL("url", raw, false) }},
		{name: "room bare ipv6 with zone", raw: "!room:fe80::1%eth0", check: validateRoomID},
	}
	for _, tc := range zonedHosts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.check(tc.raw)
			if err == nil || !strings.Contains(err.Error(), "must not include an IPv6 zone") {
				t.Fatalf("expected IPv6 zone error for %q, got %v", tc.raw, err)
			}
		})
	}
}

func TestValidateBearerToken(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		input    string
		wantErr  string
		required bool
	}{
		{name: "tuwunel prefixless 32 chars", input: "Aa00Aa00Aa00Aa00Aa00Aa00Aa00Aa00", required: true},
		{name: "synapse token", input: "syt_alice_123456_ABCdef", required: true},
		{name: "mas token", input: "mat_oauth_987654", required: true},
		{name: "ntfy token", input: "tk_exampleToken1234567890", required: false},
		{name: "jwt style token", input: "eyJhbGciOiJIUzI1NiJ9.payload_123-456.sig+=", required: true},
		{name: "empty optional allowed", input: "", required: false},
		{name: "empty required rejected", input: "", required: true, wantErr: "must not be empty"},
		{name: "oversized token rejected", input: strings.Repeat("a", maxTokenLength+1), required: true, wantErr: "exceeds maximum length"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateBearerToken("token", tc.input, tc.required)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected token %q to be accepted, got %v", tc.input, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	badChars := []struct {
		name     string
		input    string
		required bool
	}{
		{name: "leading space", input: " val123", required: true},
		{name: "trailing newline", input: "val123\n", required: true},
		{name: "carriage return", input: "val\r123", required: false},
		{name: "tab", input: "val\t123", required: true},
		{name: "nul byte", input: "val\x00123", required: true},
		{name: "del byte", input: "val\x7f123", required: true},
		{name: "non ascii", input: "val_ключ", required: true},
	}
	for _, tc := range badChars {
		t.Run("bad chars "+tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateBearerToken("token", tc.input, tc.required)
			if err == nil || !strings.Contains(err.Error(), "whitespace, control, or non-ASCII") {
				t.Fatalf("expected invalid character error, got %v", err)
			}
		})
	}
}

func TestValidateRoomID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw     string
		name    string
		wantErr string
	}{
		{name: "opaque", raw: "!opaque"},
		{name: "with homeserver", raw: "!Abc_12=x/y-z.3:matrix.example.com"},
		{name: "homeserver with port", raw: "!room:example.org:8448"},
		{name: "homeserver ipv4", raw: "!room:192.0.2.10"},
		{name: "homeserver ipv6", raw: "!room:[2001:db8::1]"},
		{name: "empty", raw: "", wantErr: "expected prefix '!'"},
		{name: "missing prefix", raw: "room:example.org", wantErr: "expected prefix '!'"},
		{name: "only prefix", raw: "!", wantErr: "cannot be empty"},
		{name: "empty localpart", raw: "!:example.org", wantErr: "invalid characters"},
		{name: "empty server", raw: "!room:", wantErr: "server name cannot be empty"},
		{name: "space in localpart", raw: "!ro om:example.org", wantErr: "invalid characters"},
		{name: "bracketed ipv4 host", raw: "!room:[127.0.0.1]", wantErr: "bracketed host must be an IPv6 address"},
		{name: "signed server port", raw: "!room:example.org:+8448", wantErr: "between 1 and 65535"},
		{name: "single-label server", raw: "!room:matrix", wantErr: "domain must contain a dot"},
		{name: "server port out of range", raw: "!room:example.org:70000", wantErr: "between 1 and 65535"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateRoomID(tc.raw)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected %q to be accepted, got %v", tc.raw, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	invalidServers := []struct {
		name string
		raw  string
	}{
		{name: "invalid server", raw: "!room:bad host"},
		{name: "newline in server", raw: "!room:\nexample.org"},
		{name: "space in server", raw: "!room: example.org"},
		{name: "opening bracket only", raw: "!room:[example.org"},
		{name: "closing bracket only", raw: "!room:127.0.0.1]"},
	}
	for _, tc := range invalidServers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := validateRoomID(tc.raw)
			if err == nil || !strings.Contains(err.Error(), "invalid server name") {
				t.Fatalf("expected invalid server error for %q, got %v", tc.raw, err)
			}
		})
	}
}
