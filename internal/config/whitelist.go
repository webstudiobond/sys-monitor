package config

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const (
	maxWhitelistListValues = 16
	maxWhitelistValues     = 512
)

// WhitelistRule suppresses notifications for SSH logins that match every dimension set on the rule.
// Every dimension is a list because one account commonly logs in from several networks with several
// keys, and a single rule per account keeps the whitelist free of repeated accounts.
type WhitelistRule struct {
	User         string
	Prefixes     []netip.Prefix
	Fingerprints []string
}

// Matches reports whether a login identified by user, source address, and key fingerprint satisfies
// every dimension set on the rule; a dimension matches when any of its values matches. A rule that
// lists neither addresses nor fingerprints matches nothing, so it can never suppress a whole account.
func (r WhitelistRule) Matches(user string, addr netip.Addr, fingerprint string) bool {
	if len(r.Prefixes) == 0 && len(r.Fingerprints) == 0 {
		return false
	}
	if r.User != "" && r.User != user {
		return false
	}
	if len(r.Prefixes) > 0 && !containsAddress(r.Prefixes, addr) {
		return false
	}
	return len(r.Fingerprints) == 0 || slices.Contains(r.Fingerprints, fingerprint)
}

func containsAddress(prefixes []netip.Prefix, addr netip.Addr) bool {
	unmapped := addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(unmapped) {
			return true
		}
	}
	return false
}

func buildWhitelistRules(raw []fileWhitelist) ([]WhitelistRule, error) {
	rules := make([]WhitelistRule, 0, len(raw))
	owners := make(map[string]int, len(raw))
	values := 0
	for i, entry := range raw {
		rule, err := parseWhitelistRule(entry)
		if err != nil {
			return nil, fmt.Errorf("audit.whitelist[%d]: %w", i, err)
		}
		values += len(rule.Prefixes) + len(rule.Fingerprints)
		if values > maxWhitelistValues {
			return nil, fmt.Errorf("audit.whitelist must contain at most %d ip and fingerprint values in total", maxWhitelistValues)
		}
		if rule.User != "" {
			if first, listed := owners[rule.User]; listed {
				return nil, fmt.Errorf("audit.whitelist[%d]: user %q is already listed in audit.whitelist[%d]", i, rule.User, first)
			}
			owners[rule.User] = i
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func parseWhitelistRule(raw fileWhitelist) (WhitelistRule, error) {
	user := strings.TrimSpace(raw.User)
	if user != "" && (len(user) > maxUserNameLength || !userNamePattern.MatchString(user)) {
		return WhitelistRule{}, errors.New("user must be a valid account name")
	}

	prefixes, err := parseWhitelistValues("ip", raw.IP, parseWhitelistPrefix)
	if err != nil {
		return WhitelistRule{}, err
	}
	fingerprints, err := parseWhitelistValues("fingerprint", raw.Fingerprint, parseWhitelistFingerprint)
	if err != nil {
		return WhitelistRule{}, err
	}
	if len(prefixes) == 0 && len(fingerprints) == 0 {
		return WhitelistRule{}, errors.New("at least one of ip or fingerprint is required")
	}
	return WhitelistRule{User: user, Prefixes: prefixes, Fingerprints: fingerprints}, nil
}

func parseWhitelistValues[T comparable](field string, raw []string, parse func(string) (T, error)) ([]T, error) {
	if raw == nil {
		return nil, nil
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s must contain at least one value", field)
	}
	if len(raw) > maxWhitelistListValues {
		return nil, fmt.Errorf("%s must contain at most %d values", field, maxWhitelistListValues)
	}

	values := make([]T, 0, len(raw))
	for i, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, fmt.Errorf("%s[%d] must not be empty", field, i)
		}
		value, err := parse(trimmed)
		if err != nil {
			return nil, fmt.Errorf("%s[%d] %w", field, i, err)
		}
		if slices.Contains(values, value) {
			return nil, fmt.Errorf("%s[%d] duplicates an earlier value", field, i)
		}
		values = append(values, value)
	}
	return values, nil
}

func parseWhitelistFingerprint(raw string) (string, error) {
	if !fingerprintPattern.MatchString(raw) {
		return "", errors.New("must be a SHA256 digest as logged by sshd")
	}
	return raw, nil
}

func parseWhitelistPrefix(raw string) (netip.Prefix, error) {
	addr, addrErr := netip.ParseAddr(raw)
	if addrErr == nil {
		if err := rejectIPv6Zone(addr); err != nil {
			return netip.Prefix{}, err
		}
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}

	prefix, prefixErr := netip.ParsePrefix(raw)
	if prefixErr != nil {
		return netip.Prefix{}, fmt.Errorf("must be an address or a CIDR prefix: %w", prefixErr)
	}
	if prefix.Bits() == 0 {
		return netip.Prefix{}, errors.New("must not cover every address")
	}

	unmapped := netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits())
	if prefix != unmapped || unmapped != unmapped.Masked() {
		return netip.Prefix{}, errors.New("must not contain host bits")
	}
	return unmapped, nil
}
