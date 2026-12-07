package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// specifierLine is one relative specifier as the specifiers command prints it: where it is, what
// it is, and where the specifier pass resolves it. Tsconfig, ConfigErrors, TypeScript and Bun are
// set for a module specifier alone, and URL for a new-url one alone; a field that is set is
// printed even where it is empty, since there "" or [] is the answer.
type specifierLine struct {
	File         string            `json:"file"`
	Form         string            `json:"form"`
	Start        int               `json:"start"`
	End          int               `json:"end"`
	Text         string            `json:"text"`
	Quote        string            `json:"quote"`
	Value        string            `json:"value"`
	API          string            `json:"api"`
	Tsconfig     *string           `json:"tsconfig,omitempty"`
	ConfigErrors *[]string         `json:"configErrors,omitempty"`
	TypeScript   *[]string         `json:"typescript,omitempty"`
	Bun          *[]string         `json:"bun,omitempty"`
	URL          *string           `json:"url,omitempty"`
	Targets      []tsbridge.Target `json:"targets"`
}

// diagnosticsLine is a file TypeScript cannot parse, with its parse diagnostics.
type diagnosticsLine struct {
	File        string                `json:"file"`
	Diagnostics []tsbridge.Diagnostic `json:"diagnostics"`
}

func newSpecifiers(dir *string, stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "specifiers [<revision>] [-- <path>...]",
		Short: "Print each relative TypeScript and JavaScript specifier of a tree, and the files the specifier pass resolves it to",
		Long: `Print, one JSON object per line, each relative specifier of each TypeScript and JavaScript
file of the revision's tree (default HEAD) whose path is one of the given paths or lies under one
(every such file when none is given), in path order and then in source order: file, form, start
and end (byte offsets of the literal, quotes included), text, quote and value, then where the
specifier pass of a file_rename resolves it in that tree. A module specifier (api "module") gives
tsconfig (the importer's own tsconfig.json, "" for none), configErrors, typescript and bun (what
ts.resolveModuleName and Bun.resolveSync resolve its value to, any ?... or #... suffix cut), and
targets, their union. A new URL(..., import.meta.url) one (api "url") gives url (the URL it
resolves to, relative to the tree's root; "" for none) and targets, the file or directory it names
in the tree. Paths are relative to the repository's root.

A file TypeScript cannot parse is printed as {"file":...,"diagnostics":[...]}, and the command
exits 1 after printing every line. It needs Bun on PATH.`,
		Args: usageArgs(func(cmd *cobra.Command, args []string) error {
			revisions := revisionCount(cmd, args)
			if revisions > 1 {
				return fmt.Errorf("specifiers takes at most one revision before --, received %d", revisions)
			}
			for _, p := range args[revisions:] {
				if clean := path.Clean(p); path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
					return fmt.Errorf("the path %q is not relative to the repository's root", p)
				}
			}
			return nil
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			revisions := revisionCount(cmd, args)
			rev := "HEAD"
			if revisions == 1 {
				rev = args[0]
			}
			code, err := specifiers(cmd.Context(), *dir, rev, args[revisions:], stdout)
			if err != nil {
				return finish(refuse.Print(stderr, err))
			}
			return finish(code)
		},
	}
}

// revisionCount is how many of args are revisions: those before --, or every one where no --
// was given.
func revisionCount(cmd *cobra.Command, args []string) int {
	if n := cmd.ArgsLenAtDash(); n >= 0 {
		return n
	}
	return len(args)
}

// specifiers prints the relative specifiers of the files of rev's tree that paths select, in the
// checkout at dir, with their resolutions, and returns the exit code: 1 where TypeScript cannot
// parse a file, else 0.
func specifiers(ctx context.Context, dir, rev string, paths []string, stdout io.Writer) (int, error) {
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		return 0, err
	}
	files, err := transform.ResolveSpecifiers(ctx, r, rev, selects(paths))
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriter(stdout)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	code := 0
	for _, f := range files {
		if len(f.Diagnostics) > 0 {
			code = 1
			if err := enc.Encode(diagnosticsLine{File: f.Path, Diagnostics: f.Diagnostics}); err != nil {
				return 0, err
			}
			continue
		}
		for i, sp := range f.Specifiers {
			if err := enc.Encode(newSpecifierLine(f.Path, sp, f.Resolutions[i])); err != nil {
				return 0, err
			}
		}
	}
	return code, w.Flush()
}

// selects is whether a path is one of paths or lies under one; every path where paths is empty.
func selects(paths []string) func(string) bool {
	clean := make([]string, len(paths))
	for i, p := range paths {
		clean[i] = path.Clean(p)
	}
	return func(p string) bool {
		if len(clean) == 0 {
			return true
		}
		for _, c := range clean {
			if c == "." || manifest.Under(p, c) {
				return true
			}
		}
		return false
	}
}

// newSpecifierLine is the line of the specifier sp of file, which resolves as res.
func newSpecifierLine(file string, sp tsbridge.Specifier, res tsbridge.Resolution) specifierLine {
	line := specifierLine{
		File: file, Form: sp.Form, Start: sp.Start, End: sp.End,
		Text: sp.Text, Quote: sp.Quote, Value: sp.Value,
		API: res.API, Targets: nonNil(res.Targets),
	}
	if res.API == "url" {
		line.URL = &res.URL
		return line
	}
	configErrors, typescript, bun := nonNil(res.ConfigErrors), nonNil(res.TypeScript), nonNil(res.Bun)
	line.Tsconfig, line.ConfigErrors, line.TypeScript, line.Bun = &res.Tsconfig, &configErrors, &typescript, &bun
	return line
}

// nonNil is s, or an empty slice for nil, so JSON prints [] rather than null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
