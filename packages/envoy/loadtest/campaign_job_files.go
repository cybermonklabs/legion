package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

const (
	campaignJobFilesLimit = 1 << 20
	campaignJobFilesLater = 128 << 10
)

func (c *campaign) refuseUncarriedRunFiles() error {
	cfg := c.st.Config
	args := slices.Concat(cfg.UpArgs, cfg.ReplayArgs)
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
		info, err := os.Stat(args[i])
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		total += info.Size()
		sizes = append(sizes, fmt.Sprintf("%s %s %d bytes", args[i-1], args[i], info.Size()))
	}
	if total > campaignJobFilesLimit-campaignJobFilesLater {
		return fmt.Errorf("a run's Job cannot carry its files: %s, %d bytes together, over the %d that one ConfigMap's %d bytes leave beside the copy's own records; give the largest as compact JSON",
			strings.Join(sizes, ", "), total, campaignJobFilesLimit-campaignJobFilesLater, campaignJobFilesLimit)
	}
	return nil
}
