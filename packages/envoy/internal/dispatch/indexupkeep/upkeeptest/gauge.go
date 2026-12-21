package upkeeptest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const gib = int64(1) << 30

// Gauge is the file the server's fixed gauge (dbgauge.Fixed) decodes at each read, field for field.
type Gauge struct {
	QuotaBytes    int64         `json:"quota_bytes"`
	SettingsBytes int64         `json:"settings_bytes"`
	UsedBytes     int64         `json:"used_bytes"`
	GrowableBytes int64         `json:"growable_bytes"`
	CurrentCores  float64       `json:"current_cores"`
	Samples       []GaugeSample `json:"samples"`
	Error         string        `json:"error"`
}

// GaugeSample is one CPU sample, its Age measured back from each read.
type GaugeSample struct {
	Age           string  `json:"age"`
	Utilization   float64 `json:"utilization"`
	ReservedCores float64 `json:"reserved_cores"`
}

// Passing is a reading every rebuild guard admits at the default settings: 724 GiB of a 1 TiB disk
// free, which less its 25 GiB reserve covers the rebuild of any index of a scratch case at a disk
// factor of 2.0; and 32 reserved cores at 5% for 15 minutes, 1.6 busy cores, under the bar of
// 0.6 × 32 with a five-core rebuild beside them, its newest sample a minute old.
func Passing() Gauge {
	g := Gauge{QuotaBytes: 1024 * gib, SettingsBytes: 1024 * gib, UsedBytes: 300 * gib, CurrentCores: 32}
	for minute := 1; minute <= 15; minute++ {
		g.Samples = append(g.Samples, GaugeSample{Age: fmt.Sprintf("%dm", minute), Utilization: 0.05, ReservedCores: 32})
	}
	return g
}

// WriteGauge replaces the file at path with g in one rename, so a server reading it at its pass
// reads the old reading or the new one, never a part of either.
func WriteGauge(path string, g Gauge) error {
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gauge-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write the fixed gauge's file %s: %w", path, err)
	}
	return nil
}
