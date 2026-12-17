package audit

import (
	"testing"
)

func TestParseLogin(t *testing.T) {
	t.Parallel()

	fingerprint := fakeFingerprint("laptop")
	tests := []struct {
		name    string
		message string
		want    login
		found   bool
	}{
		{
			name:    "key with a fingerprint",
			message: "Accepted publickey for root from 192.0.2.10 port 60566 ssh2: ED25519 " + fingerprint,
			want:    login{method: "publickey", user: "root", host: officeAddress, fingerprint: fingerprint, keyType: "ED25519"},
			found:   true,
		},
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
			message: "Accepted publickey for deploy from host.example.net port 5 ssh2: ECDSA " + fingerprint,
			want:    login{method: "publickey", user: "deploy", host: "host.example.net", fingerprint: fingerprint, keyType: "ECDSA"},
			found:   true,
		},
		{name: "rejected attempt", message: "Failed password for root from 192.0.2.10 port 1 ssh2"},
		{name: "unrelated service message", message: "Received disconnect from 192.0.2.10 port 1:11: Bye Bye [preauth]"},
		{name: "missing ssh2 marker", message: "Accepted password for alice from 198.51.100.7 port 2222"},
		{name: "missing port", message: "Accepted password for alice from 198.51.100.7 ssh2"},
		{name: "surrounded by whitespace",
			message: "  Accepted password for alice from 198.51.100.7 port 2222 ssh2  ",
			want:    login{method: "password", user: "alice", host: backupAddress},
			found:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, found := parseLogin(tc.message)
			if found != tc.found || got != tc.want {
				t.Fatalf("expected %+v, %v, got %+v, %v", tc.want, tc.found, got, found)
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
		{name: "certificate", line: "Accepted publickey for root from 192.0.2.10 port 1 ssh2: RSA-CERT " + fingerprint, want: "publickey RSA-CERT " + fingerprint},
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
