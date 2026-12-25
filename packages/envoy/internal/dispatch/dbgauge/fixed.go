package dbgauge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Fixed reads its reading from a JSON file at each Read; only DISPATCH_TEST_DATABASE_GAUGE_FILE,
// under DISPATCH_TEST_HOOKS=1, selects it. The file:
//
//	{"quota_bytes":N,"settings_bytes":N,"used_bytes":N,"growable_bytes":N,"current_cores":N,
//	 "samples":[{"age":"1m","utilization":0.4,"reserved_cores":32}],"error":""}
//
// A sample's age is measured back from the Read. A non-empty error is answered as the error.
type Fixed struct{ Path string }

// fixedFile is the file Fixed reads.
type fixedFile struct {
	QuotaBytes    int64         `json:"quota_bytes"`
	SettingsBytes int64         `json:"settings_bytes"`
	UsedBytes     int64         `json:"used_bytes"`
	GrowableBytes int64         `json:"growable_bytes"`
	CurrentCores  float64       `json:"current_cores"`
	Samples       []fixedSample `json:"samples"`
	Error         string        `json:"error"`
}

type fixedSample struct {
	Age           string  `json:"age"`
	Utilization   float64 `json:"utilization"`
	ReservedCores float64 `json:"reserved_cores"`
}

// Read decodes the file as it is now, so a test moves the reading by writing the file again.
func (f Fixed) Read(ctx context.Context) (Reading, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return Reading{}, fmt.Errorf("read the fixed gauge's file: %w", err)
	}
	var file fixedFile
	if err := json.Unmarshal(data, &file); err != nil {
		return Reading{}, fmt.Errorf("decode the fixed gauge's file %s: %w", f.Path, err)
	}
	if file.Error != "" {
		return Reading{}, errors.New(file.Error)
	}
	now := time.Now()
	samples := make([]Sample, 0, len(file.Samples))
	for _, s := range file.Samples {
		age, err := time.ParseDuration(s.Age)
		if err != nil {
			return Reading{}, fmt.Errorf("the fixed gauge's sample age %q: %w", s.Age, err)
		}
		samples = append(samples, Sample{End: now.Add(-age), Utilization: s.Utilization, ReservedCores: s.ReservedCores})
	}
	busy, newest, err := Summarize(samples)
	if err != nil {
		return Reading{}, fmt.Errorf("the fixed gauge's file %s: %w", f.Path, err)
	}
	provisioned, err := Provisioned(file.QuotaBytes, file.SettingsBytes)
	if err != nil {
		return Reading{}, fmt.Errorf("the fixed gauge's file %s: %w", f.Path, err)
	}
	return Reading{
		ProvisionedBytes: provisioned,
		FreeBytes:        provisioned - file.UsedBytes,
		ReserveBytes:     ReserveBytes(provisioned),
		GrowableBytes:    file.GrowableBytes,
		CurrentCores:     file.CurrentCores,
		BusyCores:        busy,
		NewestSample:     newest,
		ReadAt:           now,
	}, nil
}
