package lintbaseline

import (
	"errors"
	"flag"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// GoPackages is the runner's internal command. It reads source headers with the
// standard Go build context and does not load dependencies or run `go list`.
func GoPackages(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("go-packages", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flagFile := flags.String("flags", "", "golangci-lint flags file")
	var roots, excludes []string
	for name, dst := range map[string]*[]string{"package": &roots, "exclude": &excludes} {
		flags.Func(name, "Go subtree pattern", func(p string) error {
			if p == "./..." {
				*dst = append(*dst, ".")
				return nil
			}
			dir, ok := strings.CutSuffix(strings.TrimPrefix(p, "./"), "/...")
			if !ok || !strings.HasPrefix(p, "./") || !filepath.IsLocal(dir) || dir != filepath.Clean(dir) {
				return fmt.Errorf("invalid Go subtree pattern %q", p)
			}
			*dst = append(*dst, dir)
			return nil
		})
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || (len(roots) == 0 && len(excludes) != 0) {
		return fmt.Errorf("exclude requires packages")
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	ctx := build.Default
	if value := os.Getenv("GOOS"); value != "" {
		ctx.GOOS = value
	}
	if value := os.Getenv("GOARCH"); value != "" {
		ctx.GOARCH = value
	}
	if value := os.Getenv("CGO_ENABLED"); value != "" {
		ctx.CgoEnabled = value == "1"
	}
	tags, err := golangciTags(*flagFile)
	if err != nil {
		return err
	}
	ctx.BuildTags = tags
	contains := func(root, dir string) bool {
		return root == "." || dir == root || strings.HasPrefix(dir, root+string(filepath.Separator))
	}
	return filepath.WalkDir(".", func(dir string, ent fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !ent.IsDir() {
			return nil
		}
		if dir != "." {
			name := ent.Name()
			if name == "vendor" || name == "testdata" || name == "node_modules" || name[0] == '.' || name[0] == '_' {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		for _, excluded := range excludes {
			if contains(excluded, dir) {
				return filepath.SkipDir
			}
		}
		under, ancestor := false, false
		for _, root := range roots {
			under = under || contains(root, dir)
			ancestor = ancestor || contains(dir, root)
		}
		if !under {
			if ancestor {
				return nil
			}
			return filepath.SkipDir
		}
		_, err = ctx.ImportDir(dir, 0)
		var noGo *build.NoGoError
		if errors.As(err, &noGo) {
			return nil
		}
		if err != nil {
			return err
		}
		arg := "./" + filepath.ToSlash(dir)
		if dir == "." {
			arg = "./"
		}
		_, err = fmt.Fprintf(out, "%s\x00", arg)
		return err
	})
}

func golangciTags(flags string) ([]string, error) {
	data, err := os.ReadFile(flags)
	if err != nil {
		return nil, err
	}
	var config, override string
	var hasOverride bool
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		name, value, hasValue := strings.Cut(lines[i], "=")
		if name != "--config" && name != "-c" && name != "--build-tags" {
			continue
		}
		if !hasValue {
			i++
			if i == len(lines) {
				return nil, fmt.Errorf("missing value for %s", name)
			}
			value = lines[i]
		}
		if name == "--build-tags" {
			override, hasOverride = value, true
		} else {
			config = value
		}
	}
	if hasOverride {
		return strings.FieldsFunc(override, func(r rune) bool { return r == ',' || r == ' ' }), nil
	}
	if config == "" {
		return nil, nil
	}
	data, err = os.ReadFile(config)
	if err != nil {
		return nil, err
	}
	var settings struct {
		Run struct {
			BuildTags []string `yaml:"build-tags"`
		} `yaml:"run"`
	}
	if err := yaml.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("reading build tags from %s: %w", config, err)
	}
	return settings.Run.BuildTags, nil
}
