package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

type biomeTool struct{}

// biomeConfig is the report's Biome policy, which the report reads from the base. It is not named
// biome.json, which the Biome tree check would read as a nested configuration of the tree. Its
// files.maxSize is the root biome.json's, because Biome reads nothing of a file past that limit, and
// its default of 1 MiB would leave out files the tree check reads.
const biomeConfig = ".biome-quality.json"

// biomeLockEntry is the root bun.lock's top-level Biome package: `"@biomejs/biome":
// ["@biomejs/biome@2.5.15", ...]`. A nested copy is keyed `"<dependent>/@biomejs/biome"`.
var biomeLockEntry = regexp.MustCompile(`(?m)^\s*"@biomejs/biome":\s*\["@biomejs/biome@([^"]+)"`)

const (
	// biomeLinesPerFile is about a whole file, though Biome places it on line 1: its finding has no
	// line, so that its identity does not hold the text of line 1.
	biomeLinesPerFile = "style/noExcessiveLinesPerFile"
	// biomeCognitiveComplexity spans the function's name where it has one, which anchors the
	// finding in place of the function's first line, so that a change of its signature keeps it.
	biomeCognitiveComplexity = "complexity/noExcessiveCognitiveComplexity"
)

// NewBiome reports the changed TypeScript and JavaScript files with the head's Biome and the
// base's policy, in an isolated tree.
func NewBiome() run.Tool { return biomeTool{} }

func (biomeTool) Name() string       { return census.Biome }
func (biomeTool) Triggers() []string { return nil }
func (biomeTool) Configs() []string  { return []string{biomeConfig} }

// Plan reads the pin, the version the head's root bun.lock resolves for @biomejs/biome, which is
// the Biome that PrepareJS installs in the head's tree.
func (biomeTool) Plan(_ context.Context, env run.Env, _, _ []string, whole bool) (run.Plan, error) {
	lock, err := os.ReadFile(filepath.Join(env.HeadRoot, "bun.lock"))
	if err != nil {
		return run.Plan{}, &run.Unreadable{Reason: fmt.Sprintf("the head's root bun.lock, which pins Biome: %v", err)}
	}
	pin, err := biomeLockVersion(lock)
	if err != nil {
		return run.Plan{}, err
	}
	return run.Plan{Pin: pin, Whole: whole}, nil
}

// Run installs the head's tree (PrepareJS) and runs its Biome over the side's files (biomeLint):
// both sides run the head's Biome with the base's policy.
func (biomeTool) Run(ctx context.Context, env run.Env, side run.Side, plan run.Plan) (run.Result, error) {
	if err := PrepareJS(ctx, env.HeadRoot); err != nil {
		return run.Result{}, err
	}
	return biomeLint(ctx, env, side, plan.Pin, filepath.Join(env.HeadRoot, "node_modules", "@biomejs", "biome", "bin", "biome"))
}

// biomeLockVersion is the version a root bun.lock resolves for its top-level @biomejs/biome.
func biomeLockVersion(lock []byte) (string, error) {
	m := biomeLockEntry.FindSubmatch(lock)
	if m == nil {
		return "", &run.Unreadable{Reason: `the head's root bun.lock resolves no Biome: it holds no top-level "@biomejs/biome": ["@biomejs/biome@<version>", ...] entry`}
	}
	return string(m[1]), nil
}

// biomeLint runs script, Biome's CLI, which must be at pin, over the side's files in their isolated
// tree (biomeTree). --max-diagnostics=none prints every diagnostic, where Biome's default prints
// the first 20; `--` keeps a path that starts with "-" from reading as an option.
func biomeLint(ctx context.Context, env run.Env, side run.Side, pin, script string) (run.Result, error) {
	root, config, err := biomeTree(env, side)
	if err != nil {
		return run.Result{}, err
	}
	printed, err := prepareJSToolVersion(ctx, root, script)
	if err != nil {
		return run.Result{}, err
	}
	version, err := biomeVersion(printed, pin)
	if err != nil {
		return run.Result{}, err
	}
	args := []string{script, "lint", "--config-path=" + config, "--reporter=json", "--max-diagnostics=none", "--colors=off", "--"}
	args = append(args, side.Files...)
	out, err := command(ctx, root, nil, "bun", args...)
	if err != nil {
		return run.Result{}, err
	}
	findings, err := biomeParse(out, root)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: len(side.Files), Findings: findings}, nil
}

// biomeVersion is the version that printed, what `biome --version` printed trimmed, names. It must
// be the pin: a Biome of another version would count by other rules.
func biomeVersion(printed, pin string) (string, error) {
	if printed != "Version: "+pin {
		return "", &run.Unreadable{Reason: fmt.Sprintf("biome --version printed %q, not the pin %s of the head's root bun.lock", printed, pin)}
	}
	return pin, nil
}

// biomeTree copies only the side's files, and the base's policy as biomeConfig at its root, into a
// directory of their own, emptied first, and returns the directory and the policy's copy. Biome
// reads a biome.json it finds beside its inputs, so running it in either source tree is not safe;
// and the policy at the root resolves its globs against repository paths, as it would in the source
// tree. The directory is biome-tree-<side>, not biome-<side>, which Execute fills with the base's
// files where there is no base worktree.
func biomeTree(env run.Env, side run.Side) (root, config string, err error) {
	root = filepath.Join(env.Temp, "biome-tree-"+side.Name)
	if err := os.RemoveAll(root); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", "", err
	}
	for _, path := range side.Files {
		data, err := os.ReadFile(filepath.Join(side.Root, filepath.FromSlash(path)))
		if err != nil {
			return "", "", &run.Unreadable{Reason: fmt.Sprintf("biome input %s: %v", path, err)}
		}
		dst := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return "", "", err
		}
	}
	configPath, err := env.Config(biomeConfig)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return "", "", &run.Unreadable{Reason: fmt.Sprintf("biome configuration: %v", err)}
	}
	config = filepath.Join(root, biomeConfig)
	if err := os.WriteFile(config, data, 0o644); err != nil {
		return "", "", err
	}
	return root, config, nil
}

// biomePosition is a place in a file as Biome's JSON reporter gives it: a line counted from 1, and
// a column counted from 1 in characters.
type biomePosition struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// biomeDiagnostic is one diagnostic of Biome's JSON reporter.
type biomeDiagnostic struct {
	Category string `json:"category"`
	Message  string `json:"message"`
	Location *struct {
		Path  string         `json:"path"`
		Start *biomePosition `json:"start"`
		End   *biomePosition `json:"end"`
	} `json:"location"`
}

// biomeParse reads the output of Biome's JSON reporter run in root, the isolated tree: each
// diagnostic is what biomeFinding makes of it. An exit other than 0 or 1 is *run.Unreadable, and
// so is an exit 1 with no finding: every rule of the policy is an error, so Biome exits 1 only
// with a finding or when it read nothing.
func biomeParse(out output, root string) ([]diag.Finding, error) {
	diagnostics, err := biomeDecode(out)
	if err != nil {
		return nil, err
	}
	contents := map[string][]byte{}
	var findings []diag.Finding
	for _, d := range diagnostics {
		f, ok, err := biomeFinding(d, root, contents)
		if err != nil {
			return nil, err
		}
		if ok {
			findings = append(findings, f)
		}
	}
	if out.Exit == 1 && len(findings) == 0 {
		return nil, &run.Unreadable{Reason: "biome exited 1 with no finding: " + lastLines(out.Stderr, 20)}
	}
	return findings, nil
}

// biomeDecode is the diagnostics of Biome's output: an exit other than 0 or 1, output that is no
// JSON, and JSON with no summary or no diagnostics array are each *run.Unreadable.
func biomeDecode(out output) ([]biomeDiagnostic, error) {
	if out.Exit != 0 && out.Exit != 1 {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("biome exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var report struct {
		Summary     *struct{}          `json:"summary"`
		Diagnostics *[]biomeDiagnostic `json:"diagnostics"`
	}
	if err := json.Unmarshal(out.Stdout, &report); err != nil {
		return nil, &run.Unreadable{Reason: fmt.Sprintf("biome JSON (exit %d): %v: %s", out.Exit, err, lastLines(out.Stderr, 20))}
	}
	if report.Summary == nil || report.Diagnostics == nil {
		return nil, &run.Unreadable{Reason: "biome JSON has no summary or no diagnostics array"}
	}
	return *report.Diagnostics, nil
}

// biomeFinding is the finding of one diagnostic. One of `suppressions/...` is none (ok false):
// Biome says a biome-ignore comment for a rule the policy does not enable has no effect. Every
// other diagnostic must be a rule's (biomeRule) on a path inside root (biomeRelative). contents
// holds each file biomeIdentity read.
func biomeFinding(d biomeDiagnostic, root string, contents map[string][]byte) (diag.Finding, bool, error) {
	if strings.HasPrefix(d.Category, "suppressions/") {
		return diag.Finding{}, false, nil
	}
	rule, err := biomeRule(d)
	if err != nil {
		return diag.Finding{}, false, err
	}
	rel, err := biomeRelative(root, d.Location.Path)
	if err != nil {
		return diag.Finding{}, false, err
	}
	f := diag.Finding{Tool: census.Biome, Rule: rule, Path: filepath.ToSlash(rel), Line: d.Location.Start.Line, Message: d.Message}
	if err := biomeIdentity(&f, d, root, rel, contents); err != nil {
		return diag.Finding{}, false, err
	}
	return f, true, nil
}

// biomeRule is the rule of a diagnostic of a lint rule, category `lint/<group>/<rule>`:
// `<group>/<rule>`. Any other diagnostic says Biome did not read a file as the policy asks (a
// syntax error, a file past files.maxSize that it read nothing of, an internal error), and is
// *run.Unreadable, as is a diagnostic with no path, no line or no message.
func biomeRule(d biomeDiagnostic) (string, error) {
	path := ""
	if d.Location != nil {
		path = d.Location.Path
	}
	rule, isLint := strings.CutPrefix(d.Category, "lint/")
	group, name, _ := strings.Cut(rule, "/")
	if !isLint || group == "" || name == "" || strings.Contains(name, "/") {
		return "", &run.Unreadable{Reason: fmt.Sprintf("biome: a %q diagnostic, no finding of a rule, on %q: %s", d.Category, path, d.Message)}
	}
	if path == "" || d.Location.Start == nil || d.Location.Start.Line < 1 || d.Message == "" {
		return "", &run.Unreadable{Reason: fmt.Sprintf("biome JSON has an incomplete %s diagnostic on %q", rule, path)}
	}
	return rule, nil
}

// biomeRelative is path, as Biome names it, relative to root, the tree Biome read; a path outside
// it is *run.Unreadable.
func biomeRelative(root, path string) (string, error) {
	rel := path
	if filepath.IsAbs(path) {
		var err error
		if rel, err = filepath.Rel(root, path); err != nil {
			return "", &run.Unreadable{Reason: fmt.Sprintf("biome path: %v", err)}
		}
	}
	if !filepath.IsLocal(rel) {
		return "", &run.Unreadable{Reason: fmt.Sprintf("biome names %q, a path outside the tree it read", path)}
	}
	return rel, nil
}

// biomeIdentity sets what keys f beyond its rule, path and message: a file-length finding names no
// line, so the text of line 1 is no part of it; a cognitive-complexity finding takes the
// function's name as its anchor where Biome's span is a name (biomeAnchor), read from the file
// rel of root once per file through contents.
func biomeIdentity(f *diag.Finding, d biomeDiagnostic, root, rel string, contents map[string][]byte) error {
	switch f.Rule {
	case biomeLinesPerFile:
		f.Line = 0
	case biomeCognitiveComplexity:
		if d.Location.End == nil {
			return nil
		}
		content, ok := contents[rel]
		if !ok {
			var err error
			if content, err = os.ReadFile(filepath.Join(root, rel)); err != nil {
				return &run.Unreadable{Reason: fmt.Sprintf("biome finding's file: %v", err)}
			}
			contents[rel] = content
		}
		f.Anchor = biomeAnchor(content, *d.Location.Start, *d.Location.End)
	}
	return nil
}

// biomeAnchor is the text of content from start to end, Biome's span (end excluded), with
// surrounding white space trimmed, where the span lies on one line and its text is a name
// (biomeName). Else it is "", which the report fills with the line's text: Biome spans an arrow
// function's `=>` and an anonymous function expression's `function` keyword, which would give every
// such function of a file one identity.
func biomeAnchor(content []byte, start, end biomePosition) string {
	if start.Line != end.Line || start.Line < 1 || start.Column < 1 || end.Column <= start.Column {
		return ""
	}
	line := content
	for i := 1; i < start.Line; i++ {
		next := bytes.IndexByte(line, '\n')
		if next < 0 {
			return ""
		}
		line = line[next+1:]
	}
	if next := bytes.IndexByte(line, '\n'); next >= 0 {
		line = line[:next]
	}
	chars := []rune(string(bytes.TrimSuffix(line, []byte("\r"))))
	if end.Column-1 > len(chars) {
		return ""
	}
	text := strings.TrimSpace(string(chars[start.Column-1 : end.Column-1]))
	if !biomeName(text) {
		return ""
	}
	return text
}

// biomeName reports whether s names a function: an identifier, a #private name or a [computed]
// key. The keyword `function` is no name.
func biomeName(s string) bool {
	switch {
	case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		return len(s) > 2
	case strings.HasPrefix(s, "#"):
		return biomeIdentifier(s[1:])
	default:
		return s != "function" && biomeIdentifier(s)
	}
}

// biomeIdentifier reports whether s is a JavaScript identifier: a letter, `$` or `_`, then letters,
// digits, combining marks, connector punctuation, `$`, and the zero-width joiners.
func biomeIdentifier(s string) bool {
	for i, r := range s {
		start := unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || r == '$' || r == '_'
		part := unicode.In(r, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc) || r == '\u200c' || r == '\u200d'
		if !start && (i == 0 || !part) {
			return false
		}
	}
	return s != ""
}
