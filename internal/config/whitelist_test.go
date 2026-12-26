package config

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func assertWhitelistRule(t *testing.T, got, want WhitelistRule) {
	t.Helper()

	if got.User != want.User || !slices.Equal(got.Prefixes, want.Prefixes) || !slices.Equal(got.Fingerprints, want.Fingerprints) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
}

func TestParseWhitelistRule(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		wantErr string
		raw     fileWhitelist
		want    WhitelistRule
	}{
		{name: "single ipv4 address", raw: fileWhitelist{IP: []string{"192.0.2.21"}}, want: WhitelistRule{Prefixes: []netip.Prefix{addrPrefix("192.0.2.21", 32)}}},
		{name: "ipv4 subnet", raw: fileWhitelist{IP: []string{"198.51.100.0/24"}}, want: WhitelistRule{Prefixes: []netip.Prefix{mustPrefix(t, "198.51.100.0/24")}}},
		{
			name: "several networks keep their order",
			raw:  fileWhitelist{IP: []string{"203.0.113.0/24", "2001:db8::/32"}},
			want: WhitelistRule{Prefixes: []netip.Prefix{mustPrefix(t, "203.0.113.0/24"), mustPrefix(t, "2001:db8::/32")}},
		},
		{name: "single ipv6 address", raw: fileWhitelist{IP: []string{"2001:db8::1"}}, want: WhitelistRule{Prefixes: []netip.Prefix{addrPrefix("2001:db8::1", 128)}}},
		{name: "ipv4 mapped address", raw: fileWhitelist{IP: []string{"::ffff:203.0.113.7"}}, want: WhitelistRule{Prefixes: []netip.Prefix{addrPrefix("203.0.113.7", 32)}}},
		{
			name: "user and fingerprints",
			raw:  fileWhitelist{User: "backup", Fingerprint: []string{fakeFingerprint("backup key"), fakeFingerprint("spare key")}},
			want: WhitelistRule{User: "backup", Fingerprints: []string{fakeFingerprint("backup key"), fakeFingerprint("spare key")}},
		},
		{
			name: "everything combined",
			raw:  fileWhitelist{User: "root", IP: []string{"10.0.0.0/8"}, Fingerprint: []string{fakeFingerprint("root key")}},
			want: WhitelistRule{User: "root", Prefixes: []netip.Prefix{mustPrefix(t, "10.0.0.0/8")}, Fingerprints: []string{fakeFingerprint("root key")}},
		},
		{
			name: "surrounding whitespace is trimmed",
			raw:  fileWhitelist{User: " deploy ", IP: []string{" 203.0.113.20 "}},
			want: WhitelistRule{User: "deploy", Prefixes: []netip.Prefix{addrPrefix("203.0.113.20", 32)}},
		},
		{name: "empty ip list", raw: fileWhitelist{IP: []string{}}, wantErr: "ip must contain at least one value"},
		{name: "empty fingerprint list", raw: fileWhitelist{Fingerprint: []string{}}, wantErr: "fingerprint must contain at least one value"},
		{name: "empty ip element", raw: fileWhitelist{IP: []string{"203.0.113.30", ""}}, wantErr: "ip[1] must not be empty"},
		{name: "blank fingerprint element", raw: fileWhitelist{Fingerprint: []string{" "}}, wantErr: "fingerprint[0] must not be empty"},
		{name: "duplicate address", raw: fileWhitelist{IP: []string{"203.0.113.40", "203.0.113.40"}}, wantErr: "ip[1] duplicates an earlier value"},
		{
			name:    "duplicate address after normalization",
			raw:     fileWhitelist{IP: []string{"::ffff:203.0.113.50", "203.0.113.50"}},
			wantErr: "ip[1] duplicates an earlier value",
		},
		{
			name:    "duplicate fingerprint",
			raw:     fileWhitelist{Fingerprint: []string{fakeFingerprint("twin key"), fakeFingerprint("twin key")}},
			wantErr: "fingerprint[1] duplicates an earlier value",
		},
		{name: "md5 fingerprint", raw: fileWhitelist{Fingerprint: []string{"MD5:aa:bb"}}, wantErr: "fingerprint[0] must be a SHA256 digest"},
		{name: "short fingerprint", raw: fileWhitelist{Fingerprint: []string{truncatedFingerprint("short key")}}, wantErr: "fingerprint[0] must be a SHA256 digest"},
		{name: "malformed address", raw: fileWhitelist{IP: []string{"999.1.1.1"}}, wantErr: "ip[0] must be an address or a CIDR prefix"},
		{name: "ipv6 address with zone", raw: fileWhitelist{IP: []string{"fe80::1%eth0"}}, wantErr: "must not include an IPv6 zone"},
		{name: "prefix with host bits", raw: fileWhitelist{IP: []string{"192.0.2.9/24"}}, wantErr: "ip[0] must not contain host bits"},
		{name: "invalid second network names its position", raw: fileWhitelist{IP: []string{"203.0.113.60", "elsewhere"}}, wantErr: "ip[1] must be an address"},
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
			assertWhitelistRule(t, rule, tc.want)
		})
	}

	missingMatchers := []struct {
		name string
		raw  fileWhitelist
	}{
		{name: "empty rule", raw: fileWhitelist{}},
		{name: "user only rule", raw: fileWhitelist{User: "admin-only"}},
	}
	for _, tc := range missingMatchers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseWhitelistRule(tc.raw)
			if err == nil || !strings.Contains(err.Error(), "at least one of ip or fingerprint is required") {
				t.Fatalf("expected missing matcher error, got %v", err)
			}
		})
	}

	validUsers := []struct {
		name string
		user string
	}{
		{name: "service account suffix", user: "svc$"},
		{name: "uppercase user", user: "Deploy"},
		{name: "user starts with digit", user: "9lives"},
		{name: "dotted username", user: "john.doe"},
		{name: "domain username", user: "alice@example.com"},
	}
	for _, tc := range validUsers {
		t.Run("valid user "+tc.name, func(t *testing.T) {
			t.Parallel()

			rule, err := parseWhitelistRule(fileWhitelist{User: tc.user, IP: []string{"192.0.2.70"}})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rule.User != tc.user {
				t.Fatalf("expected user %q, got %q", tc.user, rule.User)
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

func TestParseWhitelistRuleRejectsDefaultRoutes(t *testing.T) {
	t.Parallel()

	routes := []struct {
		name string
		raw  string
	}{
		{name: "ipv4", raw: "0.0.0.0/0"},
		{name: "ipv6", raw: "::/0"},
		{name: "ipv4 with host bits", raw: "10.0.0.1/0"},
	}
	for _, tc := range routes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseWhitelistRule(fileWhitelist{IP: []string{tc.raw}})
			if err == nil || !strings.Contains(err.Error(), "ip[0] must not cover every address") {
				t.Fatalf("expected the default route to be rejected, got %v", err)
			}
		})
	}
}

func TestParseWhitelistRuleLimitsListLength(t *testing.T) {
	t.Parallel()

	networks := make([]string, 0, maxWhitelistListValues+1)
	for i := range maxWhitelistListValues + 1 {
		networks = append(networks, "198.51.100."+strconv.Itoa(i+1)+"/32")
	}

	if rule, err := parseWhitelistRule(fileWhitelist{IP: networks[:maxWhitelistListValues]}); err != nil || len(rule.Prefixes) != maxWhitelistListValues {
		t.Fatalf("expected %d networks to be accepted, got %+v, %v", maxWhitelistListValues, rule, err)
	}
	if _, err := parseWhitelistRule(fileWhitelist{IP: networks}); err == nil || !strings.Contains(err.Error(), "ip must contain at most 16 values") {
		t.Fatalf("expected the list length limit to surface for networks, got %v", err)
	}
	if _, err := parseWhitelistRule(fileWhitelist{Fingerprint: networks}); err == nil || !strings.Contains(err.Error(), "fingerprint must contain at most 16 values") {
		t.Fatalf("expected the list length limit to surface for fingerprints, got %v", err)
	}
}

func TestBuildWhitelistRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr string
		raw     []fileWhitelist
	}{
		{
			name: "user listed in two rules",
			raw: []fileWhitelist{
				{User: "oracle", IP: []string{"192.0.2.1"}},
				{User: "reporting", IP: []string{"192.0.2.3"}},
				{User: "oracle", Fingerprint: []string{fakeFingerprint("ops key")}},
			},
			wantErr: `audit.whitelist[2]: user "oracle" is already listed in audit.whitelist[0]`,
		},
		{
			name: "rules without a user may repeat",
			raw: []fileWhitelist{
				{IP: []string{"192.0.2.2"}},
				{Fingerprint: []string{fakeFingerprint("first key")}},
				{Fingerprint: []string{fakeFingerprint("second key")}},
			},
		},
		{name: "names are compared exactly", raw: []fileWhitelist{{User: "Operator", IP: []string{"192.0.2.4"}}, {User: "operator", IP: []string{"192.0.2.5"}}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rules, err := buildWhitelistRules(tc.raw)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("expected error %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || len(rules) != len(tc.raw) {
				t.Fatalf("expected every rule to be kept, got %+v, %v", rules, err)
			}
		})
	}
}

func TestBuildWhitelistRulesLimitsTotalValues(t *testing.T) {
	t.Parallel()

	raw := make([]fileWhitelist, 0, maxWhitelistValues/maxWhitelistListValues+1)
	for i := range maxWhitelistValues/maxWhitelistListValues + 1 {
		networks := make([]string, 0, maxWhitelistListValues)
		for j := range maxWhitelistListValues {
			networks = append(networks, "2001:db8::"+strconv.FormatInt(int64(i*maxWhitelistListValues+j+1), 16))
		}
		raw = append(raw, fileWhitelist{IP: networks})
	}

	if _, err := buildWhitelistRules(raw[:len(raw)-1]); err != nil {
		t.Fatalf("expected %d values to be accepted, got %v", maxWhitelistValues, err)
	}
	if _, err := buildWhitelistRules(raw); err == nil || !strings.Contains(err.Error(), "must contain at most 512 ip and fingerprint values in total") {
		t.Fatalf("expected the total limit to surface, got %v", err)
	}
}

func TestWhitelistRuleMatches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		login   loginIdentity
		name    string
		rule    WhitelistRule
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

	listless := []struct {
		name string
		user string
		rule WhitelistRule
	}{
		{name: "empty rule", user: "oscar", rule: WhitelistRule{}},
		{name: "user only rule", user: "peter", rule: WhitelistRule{User: "peter"}},
		{name: "user only rule for another account", user: "ruby", rule: WhitelistRule{User: "quentin"}},
	}
	for _, tc := range listless {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.rule.Matches(tc.user, mustAddr(t, "192.0.2.99"), "") {
				t.Fatal("expected a rule without ip or fingerprint to match nothing")
			}
		})
	}
}

func TestWhitelistRuleMatchesAnyValueOfEachList(t *testing.T) {
	t.Parallel()

	laptop, phone := fakeFingerprint("laptop key"), fakeFingerprint("phone key")
	rule := whitelistListRule(t, "root", []string{"192.0.2.0/26", "2001:db8:1234::/48"}, []string{laptop, phone})

	tests := []struct {
		name        string
		addr        string
		fingerprint string
		matched     bool
	}{
		{name: "first network with the first key", addr: "192.0.2.30", fingerprint: laptop, matched: true},
		{name: "second network with the second key", addr: "2001:db8:1234::5", fingerprint: phone, matched: true},
		{name: "first network with the second key", addr: "192.0.2.31", fingerprint: phone, matched: true},
		{name: "mapped address inside the first network", addr: "::ffff:192.0.2.32", fingerprint: laptop, matched: true},
		{name: "network outside both prefixes", addr: "203.0.113.5", fingerprint: laptop},
		{name: "key outside the list", addr: "192.0.2.33", fingerprint: fakeFingerprint("vault key")},
		{name: "password login carries no key", addr: "2001:db8:1234::6"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := rule.Matches("root", mustAddr(t, tc.addr), tc.fingerprint); got != tc.matched {
				t.Fatalf("expected match %t, got %t", tc.matched, got)
			}
		})
	}

	if rule.Matches("toor", mustAddr(t, "192.0.2.34"), laptop) {
		t.Fatal("expected another account to stay outside the rule")
	}
}

func TestWhitelistRuleMatchesAllocatesNothing(t *testing.T) {
	rule := whitelistListRule(t, "root", []string{"198.51.100.0/26", "2001:db8:abcd::/48"}, []string{fakeFingerprint("laptop key"), fakeFingerprint("phone key")})
	addr, fingerprint := mustAddr(t, "198.51.100.9"), fakeFingerprint("laptop key")

	if got := testing.AllocsPerRun(100, func() {
		if !rule.Matches("root", addr, fingerprint) {
			t.Fatal("expected the login to match")
		}
	}); got != 0 {
		t.Fatalf("expected matching to allocate nothing, got %v allocations per run", got)
	}
}
