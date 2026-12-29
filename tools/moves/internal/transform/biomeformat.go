package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

var biomeExts = map[string]bool{
	".ts": true, ".tsx": true,
	".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".json": true, ".jsonc": true,
	".css": true,
}

func biomeFile(p string) bool { return biomeExts[path.Ext(p)] }

func formatBiome(ctx context.Context, r *gitx.Repo, before, after string, m manifest.Manifest) (out string, err error) {
	changed, err := r.DiffPaths(ctx, before, after)
	if err != nil || len(changed) == 0 {
		return after, err
	}
	afterEntries, err := r.LsTree(ctx, after)
	if err != nil {
		return "", err
	}
	afterByPath := make(map[string]gitx.Entry, len(afterEntries))
	for _, e := range afterEntries {
		afterByPath[e.Path] = e
	}

	var targets []string
	var targetOIDs []string
	for _, p := range changed {
		if e, present := afterByPath[p]; present && biomeFile(p) && e.Type == "blob" && e.Mode != "120000" {
			targets = append(targets, p)
			targetOIDs = append(targetOIDs, e.OID)
		}
	}
	if len(targets) == 0 {
		return after, nil
	}

	biome, err := lookBiome(m)
	if err != nil {
		return "", err
	}
	original, err := r.Blobs(ctx, targetOIDs)
	if err != nil {
		return "", err
	}

	scratch, err := os.MkdirTemp("", "legion-carry-biome-format-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	if err := r.CheckoutTree(ctx, after, scratch); err != nil {
		return "", err
	}
	if err := checkBiomeConfig(scratch); err != nil {
		return "", err
	}

	if err := runBiome(ctx, biome, scratch, targets); err != nil {
		return "", err
	}

	var edits []gitx.Edit
	var written [][]byte
	for i, p := range targets {
		formatted, readErr := os.ReadFile(filepath.Join(scratch, filepath.FromSlash(p)))
		if readErr != nil {
			return "", readErr
		}
		if bytes.Equal(formatted, original[targetOIDs[i]]) {
			continue
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: afterByPath[p].Mode})
		written = append(written, formatted)
	}
	if len(edits) == 0 {
		return after, nil
	}
	ids, err := r.HashBlobs(ctx, written)
	if err != nil {
		return "", err
	}
	for i := range edits {
		edits[i].OID = ids[i]
	}
	return r.EditTree(ctx, after, edits)
}

func lookBiome(m manifest.Manifest) (string, error) {
	found, err := exec.LookPath("biome")
	if err != nil {
		return "", &refuse.Refusal{
			Kind:    "no-biome-tool",
			Subject: "biome",
			Reason:  fmt.Sprintf("map %s sets biome_format, which runs biome, and biome is not on PATH: %v", m.ID, err),
			Next:    "put biome on PATH as tools/moves/README.md, \"TypeScript and JSON files after a move\", says, and run the command again",
		}
	}
	return found, nil
}

func checkBiomeConfig(scratch string) error {
	cleanRoot := filepath.Clean(scratch) + string(filepath.Separator)
	return filepath.WalkDir(scratch, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		if name != "biome.json" && name != "biome.jsonc" {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			rel, _ := filepath.Rel(scratch, p)
			return fmt.Errorf("biome_format: %s is a symbolic link; configuration files must be regular files to prevent reading outside the checkout", rel)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return checkBiomeExtends(cleanRoot, scratch, p, data)
	})
}

func checkBiomeExtends(cleanRoot, root, configPath string, data []byte) error {
	var config struct {
		Extends json.RawMessage `json:"extends"`
	}
	if err := json.Unmarshal(data, &config); err != nil || len(config.Extends) == 0 {
		return nil
	}
	var paths []string
	var single string
	if json.Unmarshal(config.Extends, &single) == nil {
		paths = []string{single}
	} else if json.Unmarshal(config.Extends, &paths) != nil {
		return nil
	}
	dir := filepath.Dir(configPath)
	for _, p := range paths {
		resolved := filepath.Clean(filepath.Join(dir, filepath.FromSlash(p)))
		if !strings.HasPrefix(resolved, cleanRoot) && resolved != filepath.Clean(root) {
			rel, _ := filepath.Rel(root, configPath)
			return fmt.Errorf("biome_format: %s extends %q, which resolves outside the checkout", rel, p)
		}
	}
	return nil
}

func runBiome(ctx context.Context, biome, dir string, files []string) error {
	args := []string{"format", "--write"}
	for _, f := range files {
		args = append(args, "./"+f)
	}
	cmd := exec.CommandContext(ctx, biome, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		const keep = 8 << 10
		diagnostic := stderr.Bytes()
		if len(diagnostic) > keep {
			diagnostic = diagnostic[len(diagnostic)-keep:]
		}
		shown := slices.Clone(files)
		if len(shown) > 8 {
			shown = append(shown[:8], fmt.Sprintf("(and %d more)", len(files)-8))
		}
		return fmt.Errorf("biome_format: biome format --write %s, in a checkout of the transformed tree: %w\n%s", strings.Join(shown, " "), err, diagnostic)
	}
	return nil
}
