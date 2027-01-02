package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const pinsPath = "packages/envoy/internal/dispatch/store/cmd/baseline/history_pins.json"

type historyPin struct {
	Commit string `json:"commit"`
	SHA256 string `json:"sha256"`
}

type historyPins struct {
	Main    string       `json:"main"`
	Depth   int          `json:"depth"`
	Release historyPin   `json:"release"`
	Sources []historyPin `json:"sources"`
}

func pinsText(ctx context.Context, repo string, set []pgmigrate.Migration) ([]byte, error) {
	var pins historyPins
	var commits []string
	pin := func(commit string) (historyPin, error) {
		commits = append(commits, commit)
		sum, err := archiveDigest(ctx, repo, commit)
		return historyPin{Commit: commit, SHA256: sum}, err
	}
	var release string
	for _, m := range set {
		if m.Baseline == nil {
			continue
		}
		source, err := pin(m.Baseline.From)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(pins.Sources, source) {
			pins.Sources = append(pins.Sources, source)
		}
		release = m.Baseline.Release
	}
	var err error
	if pins.Release, err = pin(release); err != nil {
		return nil, err
	}
	newest, err := gitLines(ctx, repo, append([]string{"merge-base", "--independent"}, commits...)...)
	if err != nil {
		return nil, err
	}
	if len(newest) != 1 {
		return nil, fmt.Errorf("the commits that the baselines name are not one line of main's history: %s hold each other in no order", strings.Join(newest, ", "))
	}
	oldest, err := gitLines(ctx, repo, append([]string{"merge-base", "--octopus"}, commits...)...)
	if err != nil {
		return nil, err
	}
	count, err := gitText(ctx, repo, "rev-list", "--count", oldest[0]+".."+newest[0])
	if err != nil {
		return nil, err
	}
	between, err := strconv.Atoi(strings.TrimSpace(count))
	if err != nil {
		return nil, fmt.Errorf("count the commits from %s to %s: %w", oldest[0], newest[0], err)
	}
	pins.Main, pins.Depth = newest[0], between+1
	text, err := json.MarshalIndent(pins, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(text, '\n'), nil
}

func archiveDigest(ctx context.Context, repo, commit string) (string, error) {
	trees, err := moduleTrees(ctx, repo, commit)
	if err != nil {
		return "", err
	}
	var stderr strings.Builder
	archive := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "-c", "tar.umask=0002", "archive", "--format=tar", commit, "--"}, trees...)...)
	archive.Stderr = &stderr
	out, err := archive.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := archive.Start(); err != nil {
		return "", fmt.Errorf("git archive of %s: %w", commit, err)
	}
	digest := sha256.New()
	_, copied := io.Copy(digest, out)
	if err := archive.Wait(); err != nil {
		return "", fmt.Errorf("git archive of %s: %w: %s", commit, err, strings.TrimSpace(stderr.String()))
	}
	if copied != nil {
		return "", fmt.Errorf("read the archive of %s: %w", commit, copied)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
