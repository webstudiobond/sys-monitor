package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	sysDir             = "/sys"
	sysBlockDir        = "block"
	mapperNameFile     = "dm/name"
	mapperNameLimit    = 127
	maxMapperFileBytes = mapperNameLimit + 1
	nameCacheTTL       = time.Second
	maxNameCacheSize   = 64
)

var (
	mapperDevice     = regexp.MustCompile(`^dm-\d+$`)
	mapperNameFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,126}$`)
	closeRoot        = (*os.Root).Close
	openRoot         = os.OpenRoot
)

type nameCacheEntry struct {
	at   time.Time
	name string
}

func mapperName(dir, device string) (string, error) {
	root, err := openRoot(dir)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", dir, err)
	}
	name, err := readMapperName(root, device)
	if closeErr := closeRoot(root); closeErr != nil && err == nil {
		err = fmt.Errorf("close %s: %w", dir, closeErr)
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

func readMapperName(root *os.Root, device string) (string, error) {
	file, err := root.Open(path.Join(sysBlockDir, device, mapperNameFile))
	if err != nil {
		return "", fmt.Errorf("open %s/%s: %w", device, mapperNameFile, err)
	}
	return readName(file, device)
}

func readName(file io.ReadCloser, device string) (string, error) {
	data, readErr := io.ReadAll(io.LimitReader(file, maxMapperFileBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", fmt.Errorf("read %s/%s: %w", device, mapperNameFile, readErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close %s/%s: %w", device, mapperNameFile, closeErr)
	}
	text := strings.TrimSuffix(string(data), "\n")
	name := printable.Clip(text, mapperNameLimit)
	if len(data) > maxMapperFileBytes || len(text) > mapperNameLimit || !mapperNameFormat.MatchString(name) {
		return "", fmt.Errorf("%s/%s holds %q instead of a mapper name", device, mapperNameFile, name)
	}
	return name, nil
}

func (entry nameCacheEntry) fresh(now time.Time) bool {
	delta := now.Sub(entry.at)
	return delta >= 0 && delta < nameCacheTTL
}

func (s *Sink) volumeName(device string, now time.Time) string {
	if !mapperDevice.MatchString(device) {
		return ""
	}
	if entry, found := s.nameCache[device]; found && entry.fresh(now) {
		return entry.name
	}
	name, err := mapperName(s.namesDir, device)
	if err != nil {
		s.reportNameFailure(device, err)
	}
	s.cacheName(device, name, now)
	return name
}

func (s *Sink) cacheName(device, name string, now time.Time) {
	if len(s.nameCache) >= maxNameCacheSize {
		for key, entry := range s.nameCache {
			if !entry.fresh(now) {
				delete(s.nameCache, key)
			}
		}
	}
	if len(s.nameCache) < maxNameCacheSize {
		s.nameCache[device] = nameCacheEntry{at: now, name: name}
	}
}

func (s *Sink) reportNameFailure(device string, err error) {
	report := s.logger.Debug
	if !errors.Is(err, fs.ErrNotExist) && !s.nameFailureReported {
		s.nameFailureReported = true
		report = s.logger.Warn
	}
	report("mapper name is unavailable", "device", device, "error", err)
}

func location(current *fault) string {
	label := current.class.label()
	switch name := current.volume(); {
	case current.device == "" && current.class == classOther:
		return label
	case current.device == "" && current.class == classMapper:
		return label
	case current.device == "":
		return label + " — unknown device"
	case name != "":
		return fmt.Sprintf("%s — %s (%s)", label, current.device, name)
	default:
		return label + " — " + current.device
	}
}
