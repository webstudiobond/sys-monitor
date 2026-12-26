package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxTokenLength      = 4096
	maxUserNameLength   = 64
	maxServerNameLength = 128
	maxNtfyTopicLength  = 64
)

var (
	telegramTokenPattern = regexp.MustCompile(`^\d+:[A-Za-z0-9_-]{35,}$`)
	ntfyTopicPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	fingerprintPattern   = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	serverNamePattern    = regexp.MustCompile(`^[a-zA-Z0-9 ._+-]+$`)
	userNamePattern      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]*[$]?$`)
)

func normalizeServerName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	switch {
	case trimmed == "":
		return "", errors.New("server_name must not be empty")
	case len(trimmed) > maxServerNameLength:
		return "", fmt.Errorf("server_name must not exceed %d characters", maxServerNameLength)
	case !serverNamePattern.MatchString(trimmed):
		return "", errors.New("server_name may contain only letters, digits, spaces, dots, underscores, plus, and minus")
	default:
		return trimmed, nil
	}
}

func validateURL(field, rawURL string, allowInsecureHTTP bool) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", field, err)
	}

	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return fmt.Errorf("%s scheme must be http or https", field)
	case parsed.Host == "":
		return fmt.Errorf("%s host is missing", field)
	case parsed.User != nil:
		return fmt.Errorf("%s must not embed credentials", field)
	case parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Contains(rawURL, "#"):
		return fmt.Errorf("%s must not contain a query or a fragment", field)
	}

	if err := validateHostPort(parsed.Host); err != nil {
		return fmt.Errorf("%s host is invalid: %w", field, err)
	}
	if parsed.Scheme == "http" && !allowInsecureHTTP && !isLoopbackHost(parsed.Hostname()) {
		return fmt.Errorf("%s must use https for non-loopback hosts (set allow_insecure_http to override)", field)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	normalized := strings.ToLower(strings.TrimSuffix(host, "."))
	if normalized == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(normalized)
	return err == nil && addr.Unmap().IsLoopback()
}

func validateBearerToken(field, token string, required bool) error {
	if token == "" {
		if required {
			return fmt.Errorf("%s must not be empty", field)
		}
		return nil
	}
	if len(token) > maxTokenLength {
		return fmt.Errorf("%s exceeds maximum length of %d bytes", field, maxTokenLength)
	}
	for i := range len(token) {
		b := token[i]
		if b < 0x21 || b > 0x7e {
			return fmt.Errorf("%s contains whitespace, control, or non-ASCII characters", field)
		}
	}
	return nil
}

func validateHostPort(name string) error {
	host, portStr, err := net.SplitHostPort(name)
	if err == nil {
		if portErr := validatePort(portStr); portErr != nil {
			return portErr
		}
		if addr, addrErr := netip.ParseAddr(host); addrErr == nil {
			return rejectIPv6Zone(addr)
		}
		return validateDomain(host)
	}
	if strings.HasPrefix(name, "[") && strings.HasSuffix(name, "]") {
		inner := name[1 : len(name)-1]
		addr, addrErr := netip.ParseAddr(inner)
		if addrErr != nil || !addr.Is6() {
			return errors.New("bracketed host must be an IPv6 address")
		}
		return rejectIPv6Zone(addr)
	}
	if addr, addrErr := netip.ParseAddr(name); addrErr == nil {
		return rejectIPv6Zone(addr)
	}
	return validateDomain(name)
}

func validatePort(portStr string) error {
	if portStr == "" || portStr[0] < '1' || portStr[0] > '9' || !isNumericLabel(portStr) {
		return errors.New("port must be between 1 and 65535")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	return nil
}

func rejectIPv6Zone(addr netip.Addr) error {
	if addr.Zone() != "" {
		return errors.New("must not include an IPv6 zone")
	}
	return nil
}

func parseBoundedDuration(raw, field string, fallback, low, high time.Duration) (time.Duration, error) {
	if raw == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", field, err)
	}
	if parsed < low || parsed > high {
		return 0, fmt.Errorf("%s must be between %s and %s", field, low, high)
	}
	return parsed, nil
}

func validateDomain(domain string) error {
	normalized := strings.TrimSuffix(strings.ToLower(domain), ".")
	if normalized == "localhost" {
		return nil
	}
	if len(normalized) < 1 || len(normalized) > 253 {
		return errors.New("domain length must be between 1 and 253")
	}

	for label := range strings.SplitSeq(normalized, ".") {
		if err := validateDomainLabel(label); err != nil {
			return err
		}
	}

	_, tld, hasDot := strings.CutLast(normalized, ".")
	if !hasDot {
		return errors.New("domain must contain a dot")
	}
	if isNumericLabel(tld) {
		return errors.New("top-level domain cannot be purely numeric")
	}
	return nil
}

func validateDomainLabel(label string) error {
	if len(label) < 1 || len(label) > 63 {
		return errors.New("domain label length must be between 1 and 63")
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return errors.New("domain label cannot start or end with hyphen")
	}

	for i := range len(label) {
		c := label[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return errors.New("invalid character in domain label")
		}
	}
	return nil
}

func isNumericLabel(label string) bool {
	for i := range len(label) {
		if label[i] < '0' || label[i] > '9' {
			return false
		}
	}
	return true
}

func validateRoomID(roomID string) error {
	if !strings.HasPrefix(roomID, "!") {
		return errors.New("expected prefix '!'")
	}

	body := roomID[1:]
	if body == "" {
		return errors.New("room identifier cannot be empty")
	}

	localpart, server, hasServer := strings.Cut(body, ":")
	if localpart == "" || !isValidRoomLocalpart(localpart) {
		return errors.New("identifier contains invalid characters")
	}
	if !hasServer {
		return nil
	}
	if server == "" {
		return errors.New("server name cannot be empty")
	}
	if err := validateHostPort(server); err != nil {
		return fmt.Errorf("invalid server name: %w", err)
	}
	return nil
}

func isValidRoomLocalpart(localpart string) bool {
	for i := range len(localpart) {
		c := localpart[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '=' || c == '/' || c == '+' || c == '-' {
			continue
		}
		return false
	}
	return true
}
