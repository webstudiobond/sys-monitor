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
)

const (
	maxTokenLength    = 4096
	maxUserNameLength = 64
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
	case parsed.RawQuery != "" || parsed.Fragment != "":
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
	if err != nil {
		host = name
	} else {
		port, portErr := strconv.Atoi(portStr)
		if portErr != nil || port < 1 || port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
	}

	cleanHost := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if _, addrErr := netip.ParseAddr(cleanHost); addrErr == nil {
		return nil
	}
	return validateDomain(cleanHost)
}

func validateDomain(domain string) error {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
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
