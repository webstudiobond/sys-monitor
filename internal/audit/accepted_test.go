package audit

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseLogin(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("laptop")
	tests := []struct {
		want    login
		name    string
		message string
		found   bool
	}{
		{
			name:    "static secret",
			message: "Accepted password for alice from 198.51.100.7 port 2222 ssh2",
			want:    login{method: "password", user: "alice", host: backupAddress},
			found:   true,
		},
		{
			name:    "interactive challenge with a padded separator",
			message: "Accepted keyboard-interactive/pam for backup from 2001:db8::10 port 5 ssh2 : RSA " + fingerprint,
			want:    login{method: "keyboard-interactive/pam", user: "backup", host: "2001:db8::10", fingerprint: fingerprint, keyType: "RSA"},
			found:   true,
		},
		{
			name:    "hostname source",
			message: "Accepted hostbased for deploy from host.example.net port 5 ssh2",
			want:    login{method: "hostbased", user: "deploy", host: "host.example.net"},
			found:   true,
		},
		{
			name:    "marker without details",
			message: "Accepted gssapi-with-mic for mallory from 198.51.100.7 port 2222 ssh2:",
			want:    login{method: "gssapi-with-mic", user: "mallory", host: backupAddress},
			found:   true,
		},
		{
			name:    "key type without a fingerprint",
			message: "Accepted publickey for nina from 198.51.100.7 port 2222 ssh2: XMSS",
			want:    login{method: "publickey", user: "nina", host: backupAddress, keyType: "XMSS"},
			found:   true,
		},
		{
			name:    "surrounded by whitespace",
			message: "  Accepted password for alice from 198.51.100.7 port 2222 ssh2  ",
			want:    login{method: "password", user: "alice", host: backupAddress},
			found:   true,
		},
		{name: "rejected attempt", message: "Failed password for root from 192.0.2.10 port 1 ssh2"},
		{name: "unrelated service message", message: "Received disconnect from 192.0.2.10 port 1:11: Bye Bye [preauth]"},
		{name: "missing ssh2 marker", message: "Accepted password for alice from 198.51.100.7 port 2222"},
		{name: "missing port", message: "Accepted password for alice from 198.51.100.7 ssh2"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, found := parseLogin(tc.message)
			if found != tc.found || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("expected auth %q, certificate %+v, %v, got auth %q, certificate %+v, %v",
					tc.want.auth(), tc.want.certificate, tc.found, got.auth(), got.certificate, found)
			}
		})
	}
}

func TestParseLoginKeyDetails(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("oscar")
	authority := fakeFingerprint("authority")
	lookalike := "ops, on-call (serial 9) CA RSA SHA256:lookalike"
	tests := []struct {
		issued      *certificate
		name        string
		details     string
		algorithm   string
		fingerprint string
	}{
		{
			name:        "key with a fingerprint",
			details:     "ECDSA " + fingerprint,
			algorithm:   "ECDSA",
			fingerprint: fingerprint,
		},
		{
			name:        "security key",
			details:     "ED25519-SK " + fingerprint + ", signature count = 4",
			algorithm:   "ED25519-SK",
			fingerprint: fingerprint,
		},
		{
			name:        "fingerprint with a trailing comma",
			details:     "ECDSA-SK " + fingerprint + ",",
			algorithm:   "ECDSA-SK",
			fingerprint: fingerprint,
		},
		{
			name:        "key type followed by two spaces",
			details:     "ED25519-SK  " + fingerprint,
			algorithm:   "ED25519-SK",
			fingerprint: fingerprint,
		},
		{
			name:        "fingerprint followed by another token",
			details:     "ED25519 " + fingerprint + " extra",
			algorithm:   "ED25519",
			fingerprint: fingerprint,
		},
		{
			name:      "key type followed by spaces only",
			details:   "ECDSA-SK   ",
			algorithm: "ECDSA-SK",
		},
		{
			name:        "fingerprint of another hash",
			details:     "DSA MD5:01:02:03:04:05:06:07:08:09:0a:0b:0c:0d:0e:0f:10",
			algorithm:   "DSA",
			fingerprint: "MD5:01:02:03:04:05:06:07:08:09:0a:0b:0c:0d:0e:0f:10",
		},
		{
			name:        "certificate",
			details:     "ED25519-CERT " + fingerprint + " ID ops laptop (serial 1) CA ED25519 " + authority,
			algorithm:   "ED25519-CERT",
			fingerprint: fingerprint,
			issued:      &certificate{id: "ops laptop", serial: "1", caType: "ED25519", caFingerprint: authority},
		},
		{
			name:        "certificate with a key id holding spaces, commas and lookalike fields",
			details:     "RSA-CERT " + fingerprint + " ID " + lookalike + " (serial 18446744073709551615) CA RSA " + authority,
			algorithm:   "RSA-CERT",
			fingerprint: fingerprint,
			issued:      &certificate{id: lookalike, serial: "18446744073709551615", caType: "RSA", caFingerprint: authority},
		},
		{
			name:        "certificate with the details of a security key behind two spaces",
			details:     "ED25519-SK-CERT " + fingerprint + " ID security laptop (serial 7) CA XMSS  " + authority + " extra, signature count = 2",
			algorithm:   "ED25519-SK-CERT",
			fingerprint: fingerprint,
			issued:      &certificate{id: "security laptop", serial: "7", caType: "XMSS", caFingerprint: authority},
		},
		{
			name:        "certificate with an empty key id",
			details:     "DSA-CERT " + fingerprint + " ID  (serial 3) CA ECDSA " + authority,
			algorithm:   "DSA-CERT",
			fingerprint: fingerprint,
			issued:      &certificate{id: "", serial: "3", caType: "ECDSA", caFingerprint: authority},
		},
		{
			name:        "certificate with a padded separator",
			details:     " : ECDSA-SK-CERT " + fingerprint + " ID padded laptop (serial 3) CA DSA " + authority,
			algorithm:   "ECDSA-SK-CERT",
			fingerprint: fingerprint,
			issued:      &certificate{id: "padded laptop", serial: "3", caType: "DSA", caFingerprint: authority},
		},
		{
			name:        "certificate details cut off by the message limit",
			details:     "XMSS-CERT " + fingerprint + " ID long laptop identity (serial 1)",
			algorithm:   "XMSS-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate without a serial",
			details:     "ED25519-CERT " + fingerprint + " ID serial laptop CA ED25519 " + authority,
			algorithm:   "ED25519-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate whose key id ends like an authority and whose serial is cut off",
			details:     "ECDSA-CERT " + fingerprint + " ID on-call) CA RSA SHA256:lookalike (serial",
			algorithm:   "ECDSA-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate with a non numeric serial",
			details:     "DSA-CERT " + fingerprint + " ID text serial (serial x) CA ED25519 " + authority,
			algorithm:   "DSA-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate with a serial beyond the kernel range",
			details:     "ECDSA-CERT " + fingerprint + " ID huge serial (serial 18446744073709551616) CA ED25519 " + authority,
			algorithm:   "ECDSA-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate without the fingerprint of the authority",
			details:     "ECDSA-SK-CERT " + fingerprint + " ID no authority (serial 1) CA ED25519",
			algorithm:   "ECDSA-SK-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate whose authority has no fingerprint",
			details:     "RSA-CERT " + fingerprint + " ID missing fingerprint (serial 5) CA ED25519 ,",
			algorithm:   "RSA-CERT",
			fingerprint: fingerprint,
		},
		{
			name:        "certificate whose authority has no type",
			details:     "XMSS-CERT " + fingerprint + " ID typeless authority (serial 5) CA  " + authority,
			algorithm:   "XMSS-CERT",
			fingerprint: fingerprint,
		},
		{
			name: "certificate fields beyond their limits",
			details: strings.Repeat("k", 100) + " " + strings.Repeat("f", 200000) + " ID " + strings.Repeat("x", 400) + "\u202e (serial 1) CA " +
				strings.Repeat("c", 100) + " " + strings.Repeat("a", 200),
			algorithm:   strings.Repeat("k", maxKeyTypeBytes),
			fingerprint: strings.Repeat("f", maxFingerprintBytes),
			issued: &certificate{
				id: strings.Repeat("x", maxKeyIDBytes), serial: "1",
				caType: strings.Repeat("c", maxKeyTypeBytes), caFingerprint: strings.Repeat("a", maxFingerprintBytes),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			want := login{keyType: tc.algorithm, fingerprint: tc.fingerprint, certificate: tc.issued}
			want.method, want.user, want.host = "publickey", "oscar", backupAddress
			got, found := parseLogin("Accepted publickey for oscar from 198.51.100.7 port 2222 ssh2: " + tc.details)
			if !found || !reflect.DeepEqual(got, want) {
				t.Fatalf("expected auth %q, certificate %+v, got auth %q, certificate %+v, %v",
					want.auth(), want.certificate, got.auth(), got.certificate, found)
			}
		})
	}
}

func TestParseLoginBoundsUntrustedFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		want    login
		name    string
		message string
	}{
		{
			name:    "control characters in every text field",
			message: "Accepted pass\x1b[31mword for ro\u202eot from 203.0.113.9\x07 port 1 ssh2: ED\x1b25519 SHA256:\xff",
			want: login{
				method: `pass\x1b[31mword`, user: `ro\u202eot`, host: `203.0.113.9\x07`,
				keyType: `ED\x1b25519`, fingerprint: `SHA256:\xff`,
			},
		},
		{
			name:    "fields beyond their limits",
			message: "Accepted " + strings.Repeat("m", 200) + " for " + strings.Repeat("u", 200) + " from " + strings.Repeat("h", 300) + " port 1 ssh2: " + strings.Repeat("k", 100) + " " + strings.Repeat("f", 200000),
			want: login{
				method: strings.Repeat("m", maxMethodBytes), user: strings.Repeat("u", maxUserBytes), host: strings.Repeat("h", maxHostBytes),
				keyType: strings.Repeat("k", maxKeyTypeBytes), fingerprint: strings.Repeat("f", maxFingerprintBytes),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, found := parseLogin(tc.message)
			if !found || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("expected auth %q, certificate %+v, got auth %q, certificate %+v, %v",
					tc.want.auth(), tc.want.certificate, got.auth(), got.certificate, found)
			}
		})
	}
}

func TestLoginAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		want string
	}{
		{name: "ipv4", host: officeAddress, want: "192.0.2.10"},
		{name: "ipv6", host: "2001:db8::20", want: "2001:db8::20"},
		{name: "ipv4 mapped ipv6", host: "::ffff:192.0.2.10", want: "192.0.2.10"},
		{name: "hostname", host: "host.example.net"},
		{name: "escaped control character", host: "203.0.113.9\x07"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			current := login{host: tc.host}
			got := current.address()
			if got.IsValid() != (tc.want != "") || (got.IsValid() && got.String() != tc.want) {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestLoginIdentity(t *testing.T) {
	t.Parallel()

	current := login{user: "deploy", host: officeAddress, fingerprint: fakeFingerprint("laptop")}
	if got, want := current.identity(), "deploy@192.0.2.10#"+fakeFingerprint("laptop"); got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestLoginAuth(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("laptop")
	tests := []struct {
		name string
		line string
		want string
	}{
		{name: "key with a type", line: "Accepted publickey for root from 192.0.2.10 port 1 ssh2: ECDSA " + fingerprint, want: "publickey ECDSA " + fingerprint},
		{name: "certificate without its details", line: "Accepted publickey for root from 192.0.2.10 port 1 ssh2: RSA-CERT " + fingerprint, want: "publickey RSA-CERT " + fingerprint},
		{
			name: "certificate with its authority",
			line: certificateLogin("gina", "ED25519-CERT", "ED25519", "ops laptop", "1"),
			want: "publickey ED25519-CERT " + fakeFingerprint("gina") + " ID ops laptop (serial 1) CA ED25519 " + fakeFingerprint("authority"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			current, found := parseLogin(tc.line)
			if !found {
				t.Fatalf("expected %q to be an accepted login", tc.line)
			}
			if got := current.auth(); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}
