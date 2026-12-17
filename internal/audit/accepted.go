package audit

import (
	"net/netip"
	"regexp"
	"strings"
)

var acceptedPattern = regexp.MustCompile(`^Accepted (\S+) for (\S+) from (\S+) port (\d+) ssh2\b(.*)$`)

type login struct {
	method      string
	user        string
	host        string
	fingerprint string
	keyType     string
}

func parseLogin(message string) (login, bool) {
	match := acceptedPattern.FindStringSubmatch(strings.TrimSpace(message))
	if match == nil {
		return login{}, false
	}
	current := login{method: match[1], user: match[2], host: match[3]}
	detail := strings.Fields(strings.TrimLeft(match[5], " :"))
	if len(detail) >= 2 {
		current.keyType = detail[0]
		current.fingerprint = detail[1]
	}
	return current, true
}

func (l *login) address() netip.Addr {
	addr, err := netip.ParseAddr(l.host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}

func (l *login) identity() string {
	return l.user + "@" + l.host + "#" + l.fingerprint
}

func (l *login) auth() string {
	details := []string{l.method}
	if l.keyType != "" {
		details = append(details, l.keyType)
	}
	if l.fingerprint != "" {
		details = append(details, l.fingerprint)
	}
	return strings.Join(details, " ")
}
