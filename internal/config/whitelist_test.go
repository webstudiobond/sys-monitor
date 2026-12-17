package config

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParseWhitelistRule(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw     fileWhitelist
		name    string
		want    WhitelistRule
		wantErr string
	}{
		{name: "single ipv4 address", raw: fileWhitelist{IP: "192.0.2.10"}, want: WhitelistRule{Prefix: addrPrefix("192.0.2.10", 32)}},
		{name: "ipv4 subnet", raw: fileWhitelist{IP: "198.51.100.0/24"}, want: WhitelistRule{Prefix: mustPrefix(t, "198.51.100.0/24")}},
		{name: "single ipv6 address", raw: fileWhitelist{IP: "2001:db8::1"}, want: WhitelistRule{Prefix: addrPrefix("2001:db8::1", 128)}},
		{name: "ipv4 mapped address", raw: fileWhitelist{IP: "::ffff:203.0.113.7"}, want: WhitelistRule{Prefix: addrPrefix("203.0.113.7", 32)}},
		{
			name: "user and fingerprint",
			raw:  fileWhitelist{User: "backup", Fingerprint: fakeFingerprint("backup key")},
			want: WhitelistRule{User: "backup", Fingerprint: fakeFingerprint("backup key")},
		},
		{
			name: "everything combined",
			raw:  fileWhitelist{User: "root", IP: "10.0.0.0/8", Fingerprint: fakeFingerprint("root key")},
			want: WhitelistRule{User: "root", Prefix: mustPrefix(t, "10.0.0.0/8"), Fingerprint: fakeFingerprint("root key")},
		},
		{
			name: "surrounding whitespace is trimmed",
			raw:  fileWhitelist{User: " deploy ", IP: " 203.0.113.20 "},
			want: WhitelistRule{User: "deploy", Prefix: addrPrefix("203.0.113.20", 32)},
		},
		{name: "service account suffix", raw: fileWhitelist{User: "svc$"}, want: WhitelistRule{User: "svc$"}},
		{name: "uppercase user", raw: fileWhitelist{User: "Deploy"}, want: WhitelistRule{User: "Deploy"}},
		{name: "user starts with digit", raw: fileWhitelist{User: "9lives"}, want: WhitelistRule{User: "9lives"}},
		{name: "dotted username", raw: fileWhitelist{User: "john.doe"}, want: WhitelistRule{User: "john.doe"}},
		{name: "domain username", raw: fileWhitelist{User: "alice@example.com"}, want: WhitelistRule{User: "alice@example.com"}},
		{name: "empty rule", raw: fileWhitelist{}, wantErr: "at least one of user, ip, or fingerprint"},
		{name: "md5 fingerprint", raw: fileWhitelist{Fingerprint: "MD5:aa:bb"}, wantErr: "SHA256 digest"},
		{name: "short fingerprint", raw: fileWhitelist{Fingerprint: truncatedFingerprint("short key")}, wantErr: "SHA256 digest"},
		{name: "malformed address", raw: fileWhitelist{IP: "999.1.1.1"}, wantErr: "CIDR prefix"},
		{name: "prefix with host bits", raw: fileWhitelist{IP: "192.0.2.9/24"}, wantErr: "host bits"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rule, err := parseWhitelistRule(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rule != tc.want {
				t.Fatalf("expected %+v, got %+v", tc.want, rule)
			}
		})
	}

	invalidUsers := []struct {
		name string
		user string
	}{
		{name: "space in username", user: "Bad User"},
		{name: "starts with dot", user: ".hidden"},
		{name: "shell metacharacter", user: "root;id"},
		{name: "exceeds max length", user: strings.Repeat("a", maxUserNameLength+1)},
	}
	for _, tc := range invalidUsers {
		t.Run("invalid user "+tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseWhitelistRule(fileWhitelist{User: tc.user})
			if err == nil || !strings.Contains(err.Error(), "user must be a valid account name") {
				t.Fatalf("expected invalid account name error, got %v", err)
			}
		})
	}
}

func TestWhitelistRuleMatches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		login   loginIdentity
		rule    WhitelistRule
		name    string
		matched bool
	}{
		{
			name:    "exact address",
			rule:    whitelistRule(t, "", "192.0.2.10", ""),
			login:   loginIdentity{user: "alice", addr: mustAddr(t, "192.0.2.10")},
			matched: true,
		},
		{
			name:  "other address",
			rule:  whitelistRule(t, "", "192.0.2.10", ""),
			login: loginIdentity{user: "alice", addr: mustAddr(t, "192.0.2.11")},
		},
		{
			name:    "inside subnet",
			rule:    whitelistRule(t, "", "198.51.100.0/24", ""),
			login:   loginIdentity{user: "bob", addr: mustAddr(t, "198.51.100.7")},
			matched: true,
		},
		{
			name:  "outside subnet",
			rule:  whitelistRule(t, "", "198.51.100.0/24", ""),
			login: loginIdentity{user: "bob", addr: mustAddr(t, "198.51.101.7")},
		},
		{
			name:    "ipv6 address",
			rule:    whitelistRule(t, "", "2001:db8::1", ""),
			login:   loginIdentity{user: "carol", addr: mustAddr(t, "2001:db8::1")},
			matched: true,
		},
		{
			name:    "mapped address matches ipv4 rule",
			rule:    whitelistRule(t, "", "203.0.113.5", ""),
			login:   loginIdentity{user: "dave", addr: mustAddr(t, "::ffff:203.0.113.5")},
			matched: true,
		},
		{
			name:    "user only",
			rule:    whitelistRule(t, "erin", "", ""),
			login:   loginIdentity{user: "erin", addr: mustAddr(t, "192.0.2.99")},
			matched: true,
		},
		{
			name:  "other user",
			rule:  whitelistRule(t, "erin", "", ""),
			login: loginIdentity{user: "frank", addr: mustAddr(t, "192.0.2.99")},
		},
		{
			name:  "user and address must both match",
			rule:  whitelistRule(t, "frank", "192.0.2.0/24", ""),
			login: loginIdentity{user: "frank", addr: mustAddr(t, "198.51.100.1")},
		},
		{
			name:    "fingerprint",
			rule:    whitelistRule(t, "", "", fakeFingerprint("grace key")),
			login:   loginIdentity{user: "grace", addr: mustAddr(t, "192.0.2.30"), fingerprint: fakeFingerprint("grace key")},
			matched: true,
		},
		{
			name:  "other fingerprint",
			rule:  whitelistRule(t, "", "", fakeFingerprint("grace key")),
			login: loginIdentity{user: "grace", addr: mustAddr(t, "192.0.2.30"), fingerprint: fakeFingerprint("spare key")},
		},
		{
			name:    "user with fingerprint",
			rule:    whitelistRule(t, "heidi", "", fakeFingerprint("heidi key")),
			login:   loginIdentity{user: "heidi", addr: mustAddr(t, "192.0.2.31"), fingerprint: fakeFingerprint("heidi key")},
			matched: true,
		},
		{
			name:  "user with other fingerprint",
			rule:  whitelistRule(t, "heidi", "", fakeFingerprint("heidi key")),
			login: loginIdentity{user: "heidi", addr: mustAddr(t, "192.0.2.31"), fingerprint: fakeFingerprint("spare key")},
		},
		{
			name:  "other user with the same fingerprint",
			rule:  whitelistRule(t, "heidi", "", fakeFingerprint("heidi key")),
			login: loginIdentity{user: "ivan", addr: mustAddr(t, "192.0.2.32"), fingerprint: fakeFingerprint("heidi key")},
		},
		{
			name:    "empty rule matches everything",
			rule:    WhitelistRule{},
			login:   loginIdentity{user: "ivan", addr: mustAddr(t, "198.51.100.9")},
			matched: true,
		},
		{
			name:  "address cannot be parsed",
			rule:  whitelistRule(t, "", "192.0.2.10", ""),
			login: loginIdentity{user: "alina", addr: netip.Addr{}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.rule.Matches(tc.login.user, tc.login.addr, tc.login.fingerprint); got != tc.matched {
				t.Fatalf("expected match %t, got %t", tc.matched, got)
			}
		})
	}
}
