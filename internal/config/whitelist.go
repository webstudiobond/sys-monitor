package config

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// WhitelistRule suppresses notifications for SSH logins that match every field set on the rule.
type WhitelistRule struct {
	User        string
	Prefix      netip.Prefix
	Fingerprint string
}

// Matches reports whether a login identified by user, source address, and key fingerprint satisfies every field set on the rule.
func (r WhitelistRule) Matches(user string, addr netip.Addr, fingerprint string) bool {
	if r.User != "" && r.User != user {
		return false
	}
	if r.Prefix.IsValid() && !r.Prefix.Contains(addr.Unmap()) {
		return false
	}
	return r.Fingerprint == "" || r.Fingerprint == fingerprint
}

func parseWhitelistRule(raw fileWhitelist) (WhitelistRule, error) {
	user := strings.TrimSpace(raw.User)
	ip := strings.TrimSpace(raw.IP)
	fingerprint := strings.TrimSpace(raw.Fingerprint)

	if user == "" && ip == "" && fingerprint == "" {
		return WhitelistRule{}, errors.New("at least one of user, ip, or fingerprint is required")
	}
	if user != "" && (len(user) > maxUserNameLength || !userNamePattern.MatchString(user)) {
		return WhitelistRule{}, errors.New("user must be a valid account name")
	}
	if fingerprint != "" && !fingerprintPattern.MatchString(fingerprint) {
		return WhitelistRule{}, errors.New("fingerprint must be a SHA256 digest as logged by sshd")
	}

	prefix, err := parseWhitelistPrefix(ip)
	if err != nil {
		return WhitelistRule{}, err
	}
	return WhitelistRule{User: user, Prefix: prefix, Fingerprint: fingerprint}, nil
}

func parseWhitelistPrefix(raw string) (netip.Prefix, error) {
	if raw == "" {
		return netip.Prefix{}, nil
	}

	addr, addrErr := netip.ParseAddr(raw)
	if addrErr == nil {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}

	prefix, prefixErr := netip.ParsePrefix(raw)
	if prefixErr != nil {
		return netip.Prefix{}, fmt.Errorf("ip must be an address or a CIDR prefix: %w", prefixErr)
	}

	unmapped := netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits())
	if prefix != unmapped || unmapped != unmapped.Masked() {
		return netip.Prefix{}, errors.New("ip prefix must not contain host bits")
	}
	return unmapped, nil
}
