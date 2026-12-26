package config

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	requiredOwner = currentUserOwner
	os.Exit(m.Run())
}

const baseConfig = `{
  "server_name": "srv-example-01",
  "load": {
    "check_interval": "40s",
    "threshold": 3.5
  },
  "audit": {
    "repeat_window": "10m",
    "whitelist": [
      {"user": "deploy", "ip": ["192.0.2.10"]}
    ]
  },
  "channels": {
    "tg-main": {
      "type": "telegram",
      "bot_token": "100000001:tgTestTokenExample00000000000000001",
      "chat_id": "-1002003004005"
    },
    "mx-main": {
      "type": "matrix",
      "url": "https://matrix.example.com",
      "room_id": "!roomKey:matrix.example.com",
      "access_token": "syt_x"
    },
    "ntfy-main": {
      "type": "ntfy",
      "url": "https://ntfy.example.org",
      "topic": "alerts_example",
      "token": "tk_x"
    }
  }
}`

type loginIdentity struct {
	user        string
	addr        netip.Addr
	fingerprint string
}

func currentUserOwner() fileOwner {
	return fileOwner{uid: os.Geteuid(), gid: os.Getegid()}
}

func foreignUIDOwner() fileOwner {
	return fileOwner{uid: os.Geteuid() + 1, gid: os.Getegid()}
}

func foreignGIDOwner() fileOwner {
	return fileOwner{uid: os.Geteuid(), gid: os.Getegid() + 1}
}

func negativeOwner() fileOwner {
	return fileOwner{uid: -1, gid: -1}
}

func missingStatSys(_ fs.FileInfo) (*syscall.Stat_t, bool) {
	return nil, false
}

func failingFileStat(_ *os.File) (fs.FileInfo, error) {
	return nil, errors.New("simulated fstat failure")
}

func failingRootOpenFile(_ *os.Root, _ string, _ int, _ fs.FileMode) (*os.File, error) {
	return nil, errors.New("simulated open failure")
}

func closedRootOpenFile(root *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
	file, err := root.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if closeErr := file.Close(); closeErr != nil {
		return nil, closeErr
	}
	return file, nil
}

func writeOnlyRootOpenFile(root *os.Root, name string, _ int, _ fs.FileMode) (*os.File, error) {
	return root.OpenFile(name, os.O_WRONLY, 0)
}

func symlinkedRootOpenFile(_ *os.Root, _ string, _ int, _ fs.FileMode) (*os.File, error) {
	return nil, fmt.Errorf("simulated symlink swap: %w", syscall.ELOOP)
}

func failingOpenRoot(string) (*os.Root, error) {
	return nil, errors.New("simulated root failure")
}

func closedOpenRoot(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if closeErr := root.Close(); closeErr != nil {
		return nil, closeErr
	}
	return root, nil
}

func rootOfTarget(target string) func(string) (*os.Root, error) {
	return func(string) (*os.Root, error) {
		return os.OpenRoot(target)
	}
}

type ownerOnlyInfo struct {
	fs.FileInfo
}

func (i ownerOnlyInfo) Mode() fs.FileMode {
	return 0o400
}

func ownerOnlyFileStat(file *os.File) (fs.FileInfo, error) {
	info, err := defaultFileStat(file)
	if err != nil || info.IsDir() {
		return info, err
	}
	return ownerOnlyInfo{FileInfo: info}, nil
}

type irregularInfo struct {
	fs.FileInfo
}

func (i irregularInfo) Mode() fs.FileMode {
	return i.FileInfo.Mode() | fs.ModeDevice
}

func irregularFileStat(file *os.File) (fs.FileInfo, error) {
	info, err := defaultFileStat(file)
	if err != nil || info.IsDir() {
		return info, err
	}
	return irregularInfo{FileInfo: info}, nil
}

type specialBitsInfo struct {
	fs.FileInfo
	bits fs.FileMode
}

func (i specialBitsInfo) Mode() fs.FileMode {
	return i.FileInfo.Mode() | i.bits
}

func specialBitsFileStat(bits fs.FileMode) func(*os.File) (fs.FileInfo, error) {
	return func(file *os.File) (fs.FileInfo, error) {
		info, err := defaultFileStat(file)
		if err != nil {
			return nil, err
		}
		return specialBitsInfo{FileInfo: info, bits: bits}, nil
	}
}

type handleCloser struct {
	open func(string, int, fs.FileMode) (*os.File, error)
	dir  *os.File
}

func (h *handleCloser) openFile(name string, flag int, perm fs.FileMode) (*os.File, error) {
	file, err := h.open(name, flag, perm)
	h.dir = file
	return file, err
}

func (h *handleCloser) openRootFile(root *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
	file, err := root.OpenFile(name, flag, perm)
	if closeErr := h.dir.Close(); closeErr != nil {
		return nil, closeErr
	}
	return file, err
}

func closedDirFile(t *testing.T, dir string) *os.File {
	t.Helper()

	file, err := os.Open(filepath.Clean(dir))
	if err != nil {
		t.Fatalf("open %q: %v", dir, err)
	}
	if closeErr := file.Close(); closeErr != nil {
		t.Fatalf("close %q: %v", dir, closeErr)
	}
	return file
}

func openTestRoot(t *testing.T, dir string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root %q: %v", dir, err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root %q: %v", dir, closeErr)
		}
	})
	return root
}

func fakeFingerprint(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func truncatedFingerprint(seed string) string {
	full := fakeFingerprint(seed)
	return full[:len(full)-1]
}

func newConfigDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	chmodConfigEntry(t, dir, 0o700)
	return dir
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
}

func writeTrustedConfig(t *testing.T, body string) string {
	t.Helper()

	dir := newConfigDir(t)
	path := filepath.Join(dir, "config.json")
	writeTestFile(t, path, body)
	chmodConfigEntry(t, path, 0o400)
	return dir
}

func mutateConfig(t *testing.T, old, replacement string) string {
	t.Helper()

	if count := strings.Count(baseConfig, old); count != 1 {
		t.Fatalf("expected anchor %q exactly once in the base config, found %d", old, count)
	}
	return strings.Replace(baseConfig, old, replacement, 1)
}

func chmodConfigEntry(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()

	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %q: %v", path, err)
	}
}

func prepareConfigSymlink(t *testing.T, link, target string) {
	t.Helper()

	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %q -> %q: %v", link, target, err)
	}
}

func prepareSymlinkedConfigFile(t *testing.T, path string) {
	t.Helper()

	target := path + ".target.json"
	writeTestFile(t, target, "{}")
	prepareConfigSymlink(t, path, target)
}

func prepareRelativeSymlinkedConfigFile(t *testing.T, path string) {
	t.Helper()

	target := path + ".target.json"
	writeTestFile(t, target, "{}")
	prepareConfigSymlink(t, path, filepath.Base(target))
}

func prepareSymlinkedConfigDir(t *testing.T, path string) {
	t.Helper()

	prepareConfigDir(t, path+".target")
	prepareConfigSymlink(t, path, path+".target")
}

func prepareConfigDir(t *testing.T, path string) {
	t.Helper()

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", path, err)
	}
}

func prepareConfigFIFO(t *testing.T, path string) {
	t.Helper()

	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo %q: %v", path, err)
	}
}

func prepareRegularConfigEntry(t *testing.T, path string) {
	t.Helper()

	writeTestFile(t, path, "not a directory")
}

func assertTrustedPathError(t *testing.T, err error, path, wantText string) {
	t.Helper()

	if err == nil {
		t.Fatalf("expected %q to be rejected, got nil error", path)
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), wantText) {
		t.Fatalf("expected error naming %q and containing %q, got %v", path, wantText, err)
	}
}

func assertLoadSettings(t *testing.T, cfg *Config) {
	t.Helper()

	if cfg.Load.CheckInterval != 40*time.Second || cfg.Load.Threshold != 3.5 {
		t.Fatalf("unexpected load settings: %+v", cfg.Load)
	}
	if cfg.Audit.RepeatWindow != 10*time.Minute || len(cfg.Audit.Whitelist) != 1 {
		t.Fatalf("unexpected audit settings: %+v", cfg.Audit)
	}
	if rule := cfg.Audit.Whitelist[0]; rule.User != "deploy" || !slices.Equal(rule.Prefixes, []netip.Prefix{addrPrefix("192.0.2.10", 32)}) || len(rule.Fingerprints) != 0 {
		t.Fatalf("unexpected first whitelist rule: %+v", rule)
	}
}

func findChannel(t *testing.T, channels []ChannelConfig, name string) ChannelConfig {
	t.Helper()

	for i := range channels {
		ch := &channels[i]
		if ch.Name == name {
			return *ch
		}
	}
	t.Fatalf("missing channel %q in %+v", name, channels)
	return ChannelConfig{}
}

func assertChannelSettings(t *testing.T, cfg *Config) {
	t.Helper()

	if len(cfg.Channels) != 3 {
		t.Fatalf("expected 3 channels, got %+v", cfg.Channels)
	}
	mx := findChannel(t, cfg.Channels, "mx-main")
	if mx.Type != ChannelTypeMatrix || mx.Matrix.RoomID != "!roomKey:matrix.example.com" || mx.Matrix.AccessToken == "" {
		t.Fatalf("unexpected matrix settings: %+v", mx)
	}
	ntfy := findChannel(t, cfg.Channels, "ntfy-main")
	if ntfy.Type != ChannelTypeNtfy || ntfy.Ntfy.Topic != "alerts_example" || ntfy.Ntfy.Token == "" {
		t.Fatalf("unexpected ntfy settings: %+v", ntfy)
	}
	tg := findChannel(t, cfg.Channels, "tg-main")
	if tg.Type != ChannelTypeTelegram || tg.Telegram.ChatID != "-1002003004005" || tg.Telegram.BotToken == "" {
		t.Fatalf("unexpected telegram settings: %+v", tg)
	}
}

func mustAddr(t *testing.T, raw string) netip.Addr {
	t.Helper()

	addr, err := netip.ParseAddr(raw)
	if err != nil {
		t.Fatalf("parse address %q: %v", raw, err)
	}
	return addr
}

func addrPrefix(raw string, bits int) netip.Prefix {
	return netip.PrefixFrom(netip.MustParseAddr(raw), bits)
}

func mustPrefix(t *testing.T, raw string) netip.Prefix {
	t.Helper()

	prefix, err := netip.ParsePrefix(raw)
	if err != nil {
		t.Fatalf("parse prefix %q: %v", raw, err)
	}
	return prefix
}

func whitelistRule(t *testing.T, user, ip, fingerprint string) WhitelistRule {
	t.Helper()

	return whitelistListRule(t, user, listed(ip), listed(fingerprint))
}

func whitelistListRule(t *testing.T, user string, ips, fingerprints []string) WhitelistRule {
	t.Helper()

	rule, err := parseWhitelistRule(fileWhitelist{User: user, IP: ips, Fingerprint: fingerprints})
	if err != nil {
		t.Fatalf("parse whitelist rule: %v", err)
	}
	return rule
}

func listed(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}
