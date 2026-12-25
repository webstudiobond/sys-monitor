package audit

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	maxMethodBytes      = 32
	maxUserBytes        = 64
	maxHostBytes        = 200
	maxKeyTypeBytes     = 32
	maxFingerprintBytes = 64
	maxKeyIDBytes       = 64
)

var acceptedPattern = regexp.MustCompile(`^Accepted (\S+) for (\S+) from (\S+) port (\d+) ssh2\b(.*)$`)

type login struct {
	certificate *certificate
	method      string
	user        string
	host        string
	fingerprint string
	keyType     string
}

type certificate struct {
	id            string
	serial        string
	caType        string
	caFingerprint string
}

func parseLogin(message string) (login, bool) {
	match := acceptedPattern.FindStringSubmatch(strings.TrimSpace(message))
	if match == nil {
		return login{}, false
	}
	current := login{
		method: printable.Clip(match[1], maxMethodBytes),
		user:   printable.Clip(match[2], maxUserBytes),
		host:   printable.Clip(match[3], maxHostBytes),
	}
	keyType, details, _ := strings.Cut(strings.TrimLeft(match[5], " :"), " ")
	if keyType == "" {
		return current, true
	}
	current.keyType = printable.Clip(keyType, maxKeyTypeBytes)
	fingerprint, issued, found := strings.Cut(strings.TrimLeft(details, " "), " ID ")
	if found {
		current.certificate = parseCertificate(issued)
	}
	current.fingerprint = printable.Clip(firstToken(fingerprint), maxFingerprintBytes)
	return current, true
}

func firstToken(text string) string {
	token, _, _ := strings.Cut(text, ",")
	token, _, _ = strings.Cut(token, " ")
	return token
}

func parseCertificate(issued string) *certificate {
	caStart := strings.LastIndex(issued, ") CA ")
	if caStart < 0 {
		return nil
	}
	serialStart := strings.LastIndex(issued[:caStart], " (serial ")
	if serialStart < 0 {
		return nil
	}
	serial, err := strconv.ParseUint(issued[serialStart+len(" (serial "):caStart], 10, 64)
	if err != nil {
		return nil
	}
	caType, authority, found := strings.Cut(issued[caStart+len(") CA "):], " ")
	if !found {
		return nil
	}
	caFingerprint := firstToken(strings.TrimLeft(authority, " "))
	if caType == "" || caFingerprint == "" {
		return nil
	}
	return &certificate{
		id:            printable.Clip(issued[:serialStart], maxKeyIDBytes),
		serial:        strconv.FormatUint(serial, 10),
		caType:        printable.Clip(caType, maxKeyTypeBytes),
		caFingerprint: printable.Clip(caFingerprint, maxFingerprintBytes),
	}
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
	if issued := l.certificate; issued != nil {
		details = append(details, "ID "+issued.id, "(serial "+issued.serial+")", "CA "+issued.caType, issued.caFingerprint)
	}
	return strings.Join(details, " ")
}
