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
	paths, err := parseBiomeExtends(data)
	if err != nil {
		// A config we cannot parse might contain extends we cannot check.
		// Refuse it rather than failing open.
		rel, _ := filepath.Rel(root, configPath)
		return fmt.Errorf("biome_format: cannot parse %s to check extends: %w", rel, err)
	}
	if len(paths) == 0 {
		return nil
	}
	dir := filepath.Dir(configPath)
	for _, p := range paths {
		native := filepath.FromSlash(p)
		if filepath.IsAbs(native) {
			rel, _ := filepath.Rel(root, configPath)
			return fmt.Errorf("biome_format: %s extends %q, which is an absolute path", rel, p)
		}
		resolved := filepath.Clean(filepath.Join(dir, native))
		if !strings.HasPrefix(resolved, cleanRoot) && resolved != filepath.Clean(root) {
			rel, _ := filepath.Rel(root, configPath)
			return fmt.Errorf("biome_format: %s extends %q, which resolves outside the checkout", rel, p)
		}
		real, err := filepath.EvalSymlinks(resolved)
		if err == nil && real != resolved {
			cleanReal := filepath.Clean(real)
			if !strings.HasPrefix(cleanReal, cleanRoot) && cleanReal != filepath.Clean(root) {
				rel, _ := filepath.Rel(root, configPath)
				return fmt.Errorf("biome_format: %s extends %q, which is a symbolic link to %s outside the checkout", rel, p, cleanReal)
			}
		}
	}
	return nil
}

// parseBiomeExtends extracts the extends paths from biome.json or biome.jsonc
// content.  JSONC allows // and /* */ comments and trailing commas; this
// function strips them before standard JSON parsing.
func parseBiomeExtends(data []byte) ([]string, error) {
	stripped := stripJSONC(data)
	var config struct {
		Extends json.RawMessage `json:"extends"`
	}
	if err := json.Unmarshal(stripped, &config); err != nil || len(config.Extends) == 0 {
		return nil, err
	}
	var paths []string
	var single string
	if json.Unmarshal(config.Extends, &single) == nil {
		return []string{single}, nil
	}
	if json.Unmarshal(config.Extends, &paths) == nil {
		return paths, nil
	}
	return nil, nil
}

// stripJSONC removes single-line (//) and block (/* */) comments and trailing
// commas before ] or } from JSONC input, producing valid JSON.  It respects
// string boundaries so that comment markers inside strings are preserved.
func stripJSONC(data []byte) []byte {
	var out []byte
	i := 0
	for i < len(data) {
		switch {
		case data[i] == '"':
			// Copy the whole string literal, including escapes.
			out = append(out, '"')
			i++
			for i < len(data) {
				if data[i] == '\\' && i+1 < len(data) {
					out = append(out, data[i], data[i+1])
					i += 2
				} else if data[i] == '"' {
					out = append(out, '"')
					i++
					break
				} else {
					out = append(out, data[i])
					i++
				}
			}
		case i+1 < len(data) && data[i] == '/' && data[i+1] == '/':
			// Single-line comment: skip to end of line.
			i += 2
			for i < len(data) && data[i] != '\n' {
				i++
			}
		case i+1 < len(data) && data[i] == '/' && data[i+1] == '*':
			// Block comment: skip to closing */.
			i += 2
			for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
				i++
			}
			if i+1 < len(data) {
				i += 2
			}
		default:
			out = append(out, data[i])
			i++
		}
	}
	// Remove trailing commas before ] or }.
	var clean []byte
	for j := 0; j < len(out); j++ {
		if out[j] == ',' {
			// Look ahead past whitespace for ] or }.
			k := j + 1
			for k < len(out) && (out[k] == ' ' || out[k] == '\t' || out[k] == '\n' || out[k] == '\r') {
				k++
			}
			if k < len(out) && (out[k] == ']' || out[k] == '}') {
				continue // skip the trailing comma
			}
		}
		clean = append(clean, out[j])
	}
	return clean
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
