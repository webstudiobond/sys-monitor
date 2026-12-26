package reboot

import (
	"cmp"
	"strings"
)

var ignoredKernelSuffixes = []string{".old", ".bak", ".orig", "~"}

func hasIgnoredKernelSuffix(candidate string) bool {
	if strings.Contains(candidate, ".dpkg-") || strings.Contains(candidate, ".ucf-") {
		return true
	}
	for _, suffix := range ignoredKernelSuffixes {
		if strings.HasSuffix(candidate, suffix) {
			return true
		}
	}
	return false
}

func splitKernelRelease(release string) (version, flavor string) {
	parts := strings.Split(release, "-")
	if len(parts) == 1 {
		return parts[0], ""
	}
	second := parts[1]
	switch {
	case isKernelRC(second):
		return parts[0] + "~" + second, strings.Join(parts[2:], "-")
	case second != "" && isDigit(second[0]) && !isNumericFlavor(second):
		return parts[0] + "-" + second, strings.Join(parts[2:], "-")
	default:
		return parts[0], strings.Join(parts[1:], "-")
	}
}

func isKernelRC(segment string) bool {
	rest, ok := strings.CutPrefix(segment, "rc")
	if !ok {
		return false
	}
	rest = strings.TrimSuffix(rest, "+")
	return rest != "" && isAllDigits(rest)
}

func isNumericFlavor(segment string) bool {
	switch segment {
	case "386", "486", "586", "686":
		return true
	}
	digits, ok := strings.CutSuffix(segment, "k")
	return ok && digits != "" && isAllDigits(digits)
}

func isAllDigits(value string) bool {
	for i := range len(value) {
		if !isDigit(value[i]) {
			return false
		}
	}
	return true
}

func compareKernelReleases(a, b string) int {
	verA, _ := splitKernelRelease(a)
	verB, _ := splitKernelRelease(b)
	return compareDebianVersion(verA, verB)
}

func compareDebianVersion(a, b string) int {
	for a != "" || b != "" {
		ai, bi := 0, 0
		for ai < len(a) && !isDigit(a[ai]) {
			ai++
		}
		for bi < len(b) && !isDigit(b[bi]) {
			bi++
		}
		if diff := compareNonDigit(a[:ai], b[:bi]); diff != 0 {
			return diff
		}
		a, b = a[ai:], b[bi:]

		ai, bi = 0, 0
		for ai < len(a) && isDigit(a[ai]) {
			ai++
		}
		for bi < len(b) && isDigit(b[bi]) {
			bi++
		}
		if diff := compareNumeric(a[:ai], b[:bi]); diff != 0 {
			return diff
		}
		a, b = a[ai:], b[bi:]
	}
	return 0
}

func compareNonDigit(a, b string) int {
	limit := max(len(a), len(b))
	for i := range limit {
		var oa, ob int
		if i < len(a) {
			oa = orderChar(a[i])
		}
		if i < len(b) {
			ob = orderChar(b[i])
		}
		if diff := cmp.Compare(oa, ob); diff != 0 {
			return diff
		}
	}
	return 0
}

func compareNumeric(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if diff := cmp.Compare(len(a), len(b)); diff != 0 {
		return diff
	}
	return strings.Compare(a, b)
}

func orderChar(ch byte) int {
	switch {
	case ch == '~':
		return -1
	case (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z'):
		return int(ch)
	default:
		return int(ch) + 256
	}
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}
