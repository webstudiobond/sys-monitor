package storage

import (
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/printable"
)

const (
	sysBlockDir     = "/sys/block"
	mapperNameFile  = "dm/name"
	mapperNameLimit = 64
)

var (
	mapperDevice     = regexp.MustCompile(`^dm-\d+$`)
	mapperNameFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	closeRoot        = (*os.Root).Close
)

func mapperName(dir, device string) (string, error) {
	if !mapperDevice.MatchString(device) {
		return "", nil
	}
	root, err := os.OpenRoot(dir)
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
	file, err := root.Open(path.Join(device, mapperNameFile))
	if err != nil {
		return "", fmt.Errorf("open %s/%s: %w", device, mapperNameFile, err)
	}
	return readName(file, device)
}

func readName(file io.ReadCloser, device string) (string, error) {
	data, readErr := io.ReadAll(io.LimitReader(file, mapperNameLimit+1))
	closeErr := file.Close()
	if readErr != nil {
		return "", fmt.Errorf("read %s/%s: %w", device, mapperNameFile, readErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close %s/%s: %w", device, mapperNameFile, closeErr)
	}
	text := strings.TrimSpace(string(data))
	name := printable.Clip(text, mapperNameLimit)
	if len(text) > mapperNameLimit || !mapperNameFormat.MatchString(name) {
		return "", fmt.Errorf("%s/%s holds %q instead of a mapper name", device, mapperNameFile, name)
	}
	return name, nil
}

func (s *Sink) volumeName(device string) string {
	name, err := mapperName(s.namesDir, device)
	if err != nil {
		s.logger.Debug("mapper name is unavailable", "device", device, "error", err)
	}
	return name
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
