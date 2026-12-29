package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

var biomeProvisioned bool

func setupBiomeTool() {
	rloc := os.Getenv("LEGION_CARRY_BIOME")
	if rloc == "" {
		return
	}
	biome := filepath.Join(os.Getenv("TEST_SRCDIR"), rloc)
	if _, err := os.Stat(biome); err != nil {
		fmt.Fprintf(os.Stderr, "LEGION_CARRY_BIOME declared but missing: %v\n", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "biome-tool-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "biome tool dir: %v\n", err)
		os.Exit(1)
	}
	if err := os.Symlink(biome, filepath.Join(dir, "biome")); err != nil {
		fmt.Fprintf(os.Stderr, "symlink biome: %v\n", err)
		os.Exit(1)
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	biomeProvisioned = true
}

func requireBiome(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("biome"); err != nil {
		if biomeProvisioned {
			t.Fatalf("biome declared via LEGION_CARRY_BIOME but not found on PATH: %v", err)
		}
		t.Skipf("biome is not on PATH and LEGION_CARRY_BIOME is not set: %v", err)
	}
}

func biomeConfig() string {
	return `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "formatter": {
    "enabled": true,
    "indentStyle": "space",
    "indentWidth": 2
  },
  "javascript": {
    "formatter": {
      "quoteStyle": "double",
      "semicolons": "always"
    }
  }
}
`
}

func unformattedFile() string {
	return "const greeting = 'hello'\nexport { greeting }\n"
}

func formattedFile() string {
	return "const greeting = \"hello\";\nexport { greeting };\n"
}

func showContent(file string) string {
	return strings.TrimRight(file, "\n")
}

func TestBiomeFormat(t *testing.T) {
	requireBiome(t)
	t.Parallel()

	t.Run("apply reformats moved TypeScript", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{
			"biome.json":    biomeConfig(),
			"src/hello.ts":  unformattedFile(),
			"src/readme.md": "# hello\n",
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000001-biome-test",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/hello.ts")
		if want := showContent(formattedFile()); got != want {
			t.Errorf("biome_format did not format lib/hello.ts:\ngot:  %q\nwant: %q", got, want)
		}
		md := testrepo.Show(t, dir, tree, "lib/readme.md")
		if md != "# hello" {
			t.Errorf("biome_format changed a markdown file: %q", md)
		}
	})

	t.Run("bypass mutation: without biome_format the file stays unformatted", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   biomeConfig(),
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000002-biome-bypass",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  false,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/hello.ts")
		if want := showContent(unformattedFile()); got != want {
			t.Errorf("without biome_format the file should stay unformatted:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("uses repo biome config", func(t *testing.T) {
		t.Parallel()
		singleQuoteConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "formatter": { "enabled": true, "indentStyle": "space", "indentWidth": 2 },
  "javascript": { "formatter": { "quoteStyle": "single", "semicolons": "always" } }
}
`
		src := "const greeting = 'hello'\nexport { greeting }\n"
		want := "const greeting = 'hello';\nexport { greeting };"

		dir := testrepo.Init(t, map[string]string{
			"biome.json":   singleQuoteConfig,
			"src/hello.ts": src,
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000003-biome-config",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/hello.ts")
		if got != want {
			t.Errorf("biome_format did not respect repo biome config:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("formats JSON files", func(t *testing.T) {
		t.Parallel()
		badJSON := "{\n\t\"name\": \"test\",\n\t\"version\":    \"1.0.0\"\n}\n"
		dir := testrepo.Init(t, map[string]string{
			"biome.json":       biomeConfig(),
			"src/package.json": badJSON,
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000004-biome-json",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/package.json")
		if got == showContent(badJSON) {
			t.Error("biome_format did not change the badly formatted JSON")
		}
		if !strings.Contains(got, "  \"name\"") {
			t.Errorf("formatted JSON does not use 2-space indent: %q", got)
		}
	})

	t.Run("carry apply with biome_format", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   biomeConfig(),
			"src/hello.ts": unformattedFile(),
		})
		bin := testrepo.LegionCarry(t, ".")
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000005-biome-carry",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		testrepo.Commit(t, dir, map[string]string{
			manifest.RegistryDir + "/" + m.ID + "/manifest.json": mustMarshal(t, m),
		}, nil, "record map")

		out, err := testrepo.Try(dir, bin, "apply", m.ID)
		if err != nil {
			t.Fatalf("legion-carry apply: %v\n%s", err, out)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "applied")
		got := testrepo.Read(t, dir, "lib/hello.ts")
		if got != formattedFile() {
			t.Errorf("carry apply with biome_format did not format:\ngot:  %q\nwant: %q", got, formattedFile())
		}

		paths := testrepo.Paths(t, dir, "HEAD")
		for _, p := range paths {
			if strings.HasPrefix(p, "src/") && p != "src/" {
				t.Errorf("source file %s still exists after rename", p)
			}
		}

		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		head := testrepo.Git(t, dir, "rev-parse", "HEAD")
		applied := testrepo.MoveTree(t, r, base+"^{tree}", m)
		differ := testrepo.Git(t, dir, "diff-tree", "--name-only", "-r", applied, head+"^{tree}",
			"--", ".", ":(exclude,literal)"+manifest.RegistryDir+"/"+m.ID)
		if differ != "" {
			t.Errorf("the applied tree differs from a fresh apply:\n%s", differ)
		}
	})

	t.Run("refuses symlink biome.json", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{
			"src/hello.ts": unformattedFile(),
		})
		outsideDir := t.TempDir()
		marker := "PRIVATE_OUTSIDE_CONTENT_d3a8"
		outside := filepath.Join(outsideDir, "marker.json")
		if err := os.WriteFile(outside, []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "rm", "-q", "--cached", "--", "biome.json")
		if err := os.Remove(filepath.Join(dir, "biome.json")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "biome.json")); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "biome.json")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "symlink config")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000006-biome-symlink",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for symlink biome.json, got nil")
		}
		if !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("error should mention symbolic link: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends outside checkout via jsonc", func(t *testing.T) {
		t.Parallel()
		outsideConfig := `{
  // biome configuration
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["../../outside.json",], // trailing comma
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.jsonc":  outsideConfig,
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000007-biome-extends",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for extends outside checkout, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
	})

	t.Run("refuses absolute extends path", func(t *testing.T) {
		t.Parallel()
		outside := filepath.Join(t.TempDir(), "shared.json")
		if err := os.WriteFile(outside, []byte(`{"marker":"PRIVATE_ABS"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		absConfig := fmt.Sprintf(`{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": [%q],
  "formatter": { "enabled": true }
}
`, outside)
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   absConfig,
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000009-biome-abs-extends",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for absolute extends path, got nil")
		}
		if !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("error should mention absolute path: %v", err)
		}
	})

	t.Run("refuses extends target that is a symlink outside", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		marker := "PRIVATE_LINK_TARGET_e9f1"
		if err := os.WriteFile(filepath.Join(outsideDir, "other.json"), []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["./other.json"],
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   linkConfig,
			"src/hello.ts": unformattedFile(),
		})
		otherPath := filepath.Join(dir, "other.json")
		if err := os.Symlink(filepath.Join(outsideDir, "other.json"), otherPath); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "symlink extends target")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000010-biome-link-extends",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for symlink extends target, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends through symlinked parent directory", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		marker := "PRIVATE_PARENT_LINK_a7c3"
		if err := os.WriteFile(filepath.Join(outsideDir, "other.json"), []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		parentConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["./lib/other.json"],
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   parentConfig,
			"src/hello.ts": unformattedFile(),
		})
		if err := os.Symlink(outsideDir, filepath.Join(dir, "lib")); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "symlinked parent dir")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000013-biome-parent-link",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"dest"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "dest"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for symlinked parent directory, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends with colon-slash-slash in filename via symlink", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		marker := "PRIVATE_COLON_ESCAPE_f1e9"
		if err := os.WriteFile(filepath.Join(outsideDir, "file.json"), []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		colonConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["./abc://file.json"],
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   colonConfig,
			"src/hello.ts": unformattedFile(),
		})
		abcDir := filepath.Join(dir, "abc:")
		if err := os.Symlink(outsideDir, abcDir); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "colon filename symlink")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000015-biome-colon-escape",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for extends with colon-slash-slash filename, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends with comma-bracket filename via jsonc", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		marker := "PRIVATE_COMMA_BRACKET_b4d2"
		if err := os.WriteFile(filepath.Join(outsideDir, "with,].json"), []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		commaConfig := `{
  "extends": ["./with,].json",],
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.jsonc":  commaConfig,
			"src/hello.ts": unformattedFile(),
		})
		if err := os.Symlink(filepath.Join(outsideDir, "with,].json"), filepath.Join(dir, "with,].json")); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "comma bracket filename")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000012-biome-comma-bracket",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for symlink extends target with comma-bracket filename, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends outside checkout via block comment jsonc", func(t *testing.T) {
		t.Parallel()
		blockConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["../../outside.json", /* trailing */ ],
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.jsonc":  blockConfig,
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000014-biome-block-comment",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for extends outside checkout via block comment jsonc, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
	})

	t.Run("refuses extends through symlink with dotdot traversal", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		marker := "PRIVATE_DOTDOT_TRAVERSAL_c7b1"
		if err := os.MkdirAll(filepath.Join(outsideDir, "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		flagPath := filepath.Join(outsideDir, "flag.json")
		if err := os.WriteFile(flagPath, []byte(fmt.Sprintf(`{"marker":%q}`, marker)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		dotdotConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["./link/../flag.json"],
  "formatter": { "enabled": true }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   dotdotConfig,
			"flag.json":    `{"harmless": true}` + "\n",
			"src/hello.ts": unformattedFile(),
		})
		if err := os.Symlink(filepath.Join(outsideDir, "deep"), filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, dir, "add", "-A")
		testrepo.Git(t, dir, "commit", "-q", "--no-verify", "-m", "dotdot traversal")
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000016-biome-dotdot-traversal",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for extends through symlink with dotdot traversal, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), outsideDir) {
			t.Fatalf("error leaks private path or marker: %v", err)
		}
	})

	t.Run("refuses extends outside checkout via cr-only line comment jsonc", func(t *testing.T) {
		t.Parallel()
		crConfig := "{\"extends\": [\"../../outside.json\",//comment\r],\n\"formatter\": { \"enabled\": true }\n}\n"
		dir := testrepo.Init(t, map[string]string{
			"biome.jsonc":  crConfig,
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000017-biome-cr-comment",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		_, err = transform.Apply(ctx, r, base+"^{tree}", m)
		if err == nil {
			t.Fatal("expected an error for extends outside checkout via cr-only line comment, got nil")
		}
		if !strings.Contains(err.Error(), "outside the checkout") {
			t.Fatalf("error should mention outside the checkout: %v", err)
		}
	})

	t.Run("accepts extends double-slash sentinel", func(t *testing.T) {
		t.Parallel()
		slashConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": "//",
  "formatter": { "enabled": true, "indentStyle": "space", "indentWidth": 2 }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":   slashConfig,
			"src/hello.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000018-biome-double-slash",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/hello.ts")
		if want := showContent(formattedFile()); got != want {
			t.Errorf("biome_format did not format with extends //:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("accepts valid in-tree extends", func(t *testing.T) {
		t.Parallel()
		baseConfig := `{
  "$schema": "https://biomejs.dev/schemas/2.5.15/schema.json",
  "extends": ["./shared/base.json"],
  "formatter": { "enabled": true, "indentStyle": "space", "indentWidth": 2 }
}
`
		sharedConfig := `{
  "linter": { "enabled": false }
}
`
		dir := testrepo.Init(t, map[string]string{
			"biome.json":       baseConfig,
			"shared/base.json": sharedConfig,
			"src/hello.ts":     unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000011-biome-valid-extends",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/hello.ts")
		if want := showContent(formattedFile()); got != want {
			t.Errorf("biome_format did not format with valid extends:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("formats file with leading dash in name", func(t *testing.T) {
		t.Parallel()
		dir := testrepo.Init(t, map[string]string{
			"biome.json":        biomeConfig(),
			"src/-dash-file.ts": unformattedFile(),
		})
		ctx := testrepo.Context(context.Background())
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		m := manifest.Manifest{
			ID:           "20261228000008-biome-dash",
			Kind:         manifest.FileRename,
			Sources:      []string{"src"},
			Destinations: []string{"lib"},
			BiomeFormat:  true,
			Reads:        []string{"src/**"},
			Writes:       []string{"src", "lib"},
		}
		tree := testrepo.MoveTree(t, r, base+"^{tree}", m)
		got := testrepo.Show(t, dir, tree, "lib/-dash-file.ts")
		if want := showContent(formattedFile()); got != want {
			t.Errorf("biome_format did not format file with leading dash:\ngot:  %q\nwant: %q", got, want)
		}
	})
}

func mustMarshal(t *testing.T, m manifest.Manifest) string {
	t.Helper()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(append(data, '\n'))
}
