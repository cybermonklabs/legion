package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	campaignJobFilesLimit = 1 << 20
	campaignJobFilesLater = 128 << 10
)

// keepGzipped keeps the profile as the runs' Jobs carry it: beside the mix, its plain JSON is over
// what one Secret holds.
func keepGzipped(src, dst string) (string, error) {
	b, _, err := neighbourProfileBytes(src)
	if err != nil {
		return "", err
	}
	if dst, err = filepath.Abs(dst); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	return dst, os.WriteFile(dst, buf.Bytes(), 0o644)
}

func (c *campaign) refuseUncarriedRunFiles() error {
	cfg := c.st.Config
	args := slices.Concat(cfg.UpArgs, cfg.ReplayArgs, cfg.HeadroomMix)
	if cfg.Schedule != "" {
		args = append(args, "--schedule", cfg.Schedule)
	}
	if cfg.NeighbourProfile != "" && slices.ContainsFunc(c.table.Shapes, func(s tableShape) bool { return s.Case == shapeShared }) {
		args = append(args, "--neighbour-profile", cfg.NeighbourProfile)
	}
	var total int64
	var sizes []string
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i-1], "--") || strings.HasPrefix(args[i], "--") {
			continue
		}
		path := args[i]
		if slices.Contains(campaignStepFlags, args[i-1]) {
			_, path, _ = strings.Cut(path, "=")
		}
		size, err := cfg.carriedSize(args[i-1], path)
		if err != nil {
			continue
		}
		if args[i-1] == campaignItemsFlag {
			if size > campaignJobFilesLimit {
				return fmt.Errorf("a run's Job cannot carry %s %s: compressed it is %d bytes, over the %d of the Secret that holds it alone", campaignItemsFlag, path, size, campaignJobFilesLimit)
			}
			continue
		}
		total += size
		sizes = append(sizes, fmt.Sprintf("%s %s %d bytes", args[i-1], path, size))
	}
	if total > campaignJobFilesLimit-campaignJobFilesLater {
		return fmt.Errorf("a run's Job cannot carry its files: %s, %d bytes together, over the %d that one Secret's %d bytes leave beside the copy's own records; give the largest as compact JSON",
			strings.Join(sizes, ", "), total, campaignJobFilesLimit-campaignJobFilesLater, campaignJobFilesLimit)
	}
	return nil
}
