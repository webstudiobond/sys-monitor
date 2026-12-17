package load

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	psiShortCPU = 20.0
	psiShortIO  = 15.0
	psiShortMem = 10.0
	psiLongAny  = 5.0
)

type loadAverage struct {
	one     float64
	five    float64
	fifteen float64
}

type psiSample struct {
	avg10 float64
	avg60 float64
}

type pressure struct {
	cpuSome   *psiSample
	ioFull    *psiSample
	ioSome    *psiSample
	memFull   *psiSample
	memSome   *psiSample
	available bool
}

func readLoadAverage(proc *procfs) (loadAverage, error) {
	data, err := proc.readFile("loadavg")
	if err != nil {
		return loadAverage{}, err
	}
	return parseLoadAverage(data)
}

func parseLoadAverage(data []byte) (loadAverage, error) {
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return loadAverage{}, fmt.Errorf("malformed loadavg %q: want three averages", strings.TrimSpace(string(data)))
	}

	var avg loadAverage
	for index, target := range []*float64{&avg.one, &avg.five, &avg.fifteen} {
		value, err := strconv.ParseFloat(fields[index], 64)
		if err != nil {
			return loadAverage{}, fmt.Errorf("malformed loadavg %q: %w", fields[index], err)
		}
		*target = value
	}
	return avg, nil
}

func (a loadAverage) exceeds(threshold float64) bool {
	return a.one > threshold
}

func readPressure(proc *procfs) pressure {
	var current pressure
	if data, ok := proc.readOptional("pressure/cpu"); ok {
		current.cpuSome, _ = parsePressureFile(data)
	}
	if data, ok := proc.readOptional("pressure/io"); ok {
		current.ioSome, current.ioFull = parsePressureFile(data)
	}
	if data, ok := proc.readOptional("pressure/memory"); ok {
		current.memSome, current.memFull = parsePressureFile(data)
	}
	current.available = current.cpuSome != nil || current.ioSome != nil || current.memSome != nil
	return current
}

func parsePressureFile(data []byte) (some, full *psiSample) {
	for line := range strings.SplitSeq(string(data), "\n") {
		kind, fields, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		sample := parsePSISample(fields)
		switch kind {
		case "some":
			some = sample
		case "full":
			full = sample
		}
	}
	return some, full
}

func parsePSISample(fields string) *psiSample {
	var avg10, avg60 float64
	var seen10, seen60 bool
	for field := range strings.SplitSeq(fields, " ") {
		key, raw, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		switch key {
		case "avg10":
			avg10, seen10 = value, true
		case "avg60":
			avg60, seen60 = value, true
		}
	}
	if !seen10 || !seen60 {
		return nil
	}
	return &psiSample{avg10: avg10, avg60: avg60}
}

func (s *psiSample) confirms(shortLimit float64) bool {
	return s != nil && s.avg10 >= shortLimit && s.avg60 >= psiLongAny
}

func (p pressure) confirms() bool {
	if !p.available {
		return true
	}
	return p.cpuSome.confirms(psiShortCPU) || p.ioSome.confirms(psiShortIO) || p.memSome.confirms(psiShortMem)
}
