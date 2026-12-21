package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const Ident = `[A-Za-z_][A-Za-z0-9_]*`

var (
	modelIDPattern = fullMatch(`[a-z][a-z0-9]*(-[a-z0-9]+)*`)
	seedPattern    = fullMatch(SeedPattern)
	identPattern   = fullMatch(Ident)
	integerPattern = fullMatch(`[1-9][0-9]*`)
	ownerPattern   = fullMatch(`[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*`)
	binaryPattern  = fullMatch(`[A-Za-z0-9_-][A-Za-z0-9_.-]*`)
	fuzzPattern    = fullMatch(`Fuzz` + Ident + `|Fuzz`)
	tagPattern     = fullMatch(`[A-Za-z0-9_.]+`)
	theoremPattern = fullMatch(Ident + `(?:\.` + Ident + `)*`)
)

var theorem = regexp.MustCompile(`(?m)^\s*(?:private\s+)?theorem\s+([^\s\[({:]+)`)
var quintComments = regexp.MustCompile(`//[^\n]*|/\*[\s\S]*?\*/|"(?:\\.|[^"\\])*"`)
var quintTokens = regexp.MustCompile(Ident + `(?:::` + Ident + `)*|[{}]`)

// quintImport finds the file of each Quint import or export, outside comments: `... from "./file"`.
var quintImport = regexp.MustCompile(`//[^\n]*|/\*[\s\S]*?\*/|\bfrom\s+"([^"]+)"`)

func IsIdent(s string) bool { return identPattern.matches(s) }

// LeanTheoremName returns the declaration name if the line begins a theorem.
func LeanTheoremName(line string) string {
	if m := theorem.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

type validator struct {
	prefix, root, git string
	record            func(string)
	workUses          func() ([]string, error) // the root go.work's use paths, read once per load
}

func (v validator) error(field, reason string) *Error {
	if field != "" {
		field += ": "
	} else if prefix, ok := strings.CutSuffix(v.prefix, "."); ok {
		return &Error{prefix + ": " + reason}
	}
	return &Error{v.prefix + field + reason}
}

func (v validator) fields(value any, field, required, optional string) (object, error) {
	o, ok := value.(object)
	if !ok {
		return o, v.error(field, "expected an object")
	}
	if field != "" {
		field += "."
	}
	for _, key := range strings.Fields(required) {
		if !o.has(key) {
			return o, v.error(field+key, "required")
		}
	}
	allowed := strings.Fields(required + " " + optional)
	for _, key := range o.keys {
		if !slices.Contains(allowed, key) {
			return o, v.error(field+key, "unknown field")
		}
	}
	return o, nil
}

func (v validator) array(o object, key, field string) ([]any, error) {
	a, ok := o.get(key).([]any)
	if !ok {
		return nil, v.error(field, "expected an array")
	}
	return a, nil
}

func (v validator) optionalArray(o object, key, field string) ([]any, error) {
	if !o.has(key) {
		return nil, nil
	}
	return v.array(o, key, field)
}

func (v validator) unique(value any, seen set, field string, namePattern pattern) error {
	if !nonempty(value) {
		return v.error(field, "expected a non-empty string")
	}
	if namePattern.regexp != nil && !namePattern.matches(value) {
		return v.error(field, "expected "+namePattern.raw)
	}
	s := value.(string)
	if seen[s] {
		return v.error(field, "duplicate name")
	}
	seen[s] = true
	return nil
}

func nonempty(value any) bool {
	s, ok := value.(string)
	return ok && strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "\x00\r\n")
}

func positive(value any) bool {
	n, ok := value.(json.Number)
	return ok && integerPattern.matches(string(n))
}

func relative(value any) bool {
	s, ok := value.(string)
	return ok && s != "" && !filepath.IsAbs(s) && !strings.ContainsAny(s, "\x00\n\r") && !slices.Contains(strings.Split(s, "/"), "..")
}

// resolve follows symlinks as the kernel and the scratch copy do: one component at a time, a link
// where the walk meets it, so a `..` after a link leaves the link's target, not the directory that
// holds the link. A component that does not exist yet is taken as it is, and the rest of the path
// applies to it. Where visit is not nil, it is called with each symlink the resolution follows,
// those in the parent directories included.
func resolve(path string, visit func(string)) (string, error) {
	start, links := ".", 0
	if filepath.IsAbs(path) {
		start = string(filepath.Separator)
	}
	return resolveFrom(start, path, &links, visit)
}

// resolveFrom applies the components of path to dir, which holds no symlink.
func resolveFrom(dir, path string, links *int, visit func(string)) (string, error) {
	for name := range strings.SplitSeq(path, string(filepath.Separator)) {
		switch name {
		case "", ".":
			continue
		case "..":
			dir = filepath.Join(dir, name)
			continue
		}
		next := filepath.Join(dir, name)
		target, err := os.Readlink(next)
		if err != nil {
			dir = next
			continue
		}
		if *links++; *links > 255 {
			return "", fmt.Errorf("too many symlinks resolving %s", path)
		}
		if visit != nil {
			visit(next)
		}
		if filepath.IsAbs(target) {
			dir = string(filepath.Separator)
		}
		if dir, err = resolveFrom(dir, target, links, visit); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (v validator) recordPath(full string) {
	if v.record != nil {
		if rel, err := filepath.Rel(v.root, full); err == nil {
			v.record(rel)
		}
	}
}

func (v validator) path(value any, field, parent, kind string) (string, error) {
	if !relative(value) {
		return "", v.error(field, "expected a relative path without ..")
	}
	if parent == "" {
		parent = v.root
	}
	name := value.(string)
	full := filepath.Join(parent, name)
	v.recordPath(full)
	resolved, err := resolve(full, nil)
	if err != nil {
		return "", v.error(field, err.Error())
	}
	if !Within(parent, resolved) {
		return "", v.error(field, "path leaves its directory")
	}
	if !fileKind(full, kind) {
		return "", v.error(field, kind+" does not exist: "+name)
	}
	return resolved, nil
}

// Within reports lexical containment (including equality). Resolve symlinks first if needed.
func Within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && filepath.IsLocal(rel)
}

// ReadSource reads UTF-8 source and normalizes CRLF and lone CR to LF.
func ReadSource(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		for i := 0; i < len(data); {
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n == 1 {
				return nil, fmt.Errorf("invalid UTF-8 at byte offset %d", i)
			}
			i += n
		}
	}
	if bytes.IndexByte(data, '\r') >= 0 {
		data = []byte(NormalizeLines(string(data)))
	}
	return data, nil
}

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// NormalizeLines treats CRLF and lone CR as LF.
func NormalizeLines(text string) string {
	if strings.ContainsRune(text, '\r') {
		return lineEndings.Replace(text)
	}
	return text
}

// Lines reads LF, CRLF and CR lines without their terminators.
func Lines(text string) iter.Seq[string] {
	text = NormalizeLines(text)
	return func(yield func(string) bool) {
		for line := range strings.Lines(text) {
			if !yield(strings.TrimSuffix(line, "\n")) {
				return
			}
		}
	}
}

func product(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) >= 2 && parts[0] == "packages" {
		return parts[1]
	}
	return ""
}

func (v validator) quintMain(entry QuintEntry, field, dir string) (map[string]string, error) {
	path, err := v.path(entry.Main, field+".main", dir, "file")
	if err != nil {
		return nil, err
	}
	if !identPattern.matches(entry.Module) {
		return nil, v.error(field+"."+entry.ModuleField, "expected a Quint module name")
	}
	source, err := ReadSource(path)
	if err != nil {
		return nil, v.error(field+".main", err.Error())
	}
	defs := quintDefinitions(source, entry.Module)
	if defs == nil {
		return nil, v.error(field+"."+entry.ModuleField, fmt.Sprintf("%s is not declared in %s", entry.Module, filepath.Base(entry.Main)))
	}
	return defs, nil
}

func quintDefinitions(source []byte, module string) map[string]string {
	// This is an offline declaration read, not a substitute for Quint's parser or typechecker.
	tokens := quintTokens.FindAllString(quintComments.ReplaceAllString(string(source), " "), -1)
	scope := 0
	var defs map[string]string
	for i, token := range tokens {
		switch {
		case scope == 0 && token == "module" && i+2 < len(tokens) && tokens[i+1] == module && tokens[i+2] == "{":
			defs = make(map[string]string)
		case token == "{":
			scope++
		case token == "}":
			scope--
			if defs != nil && scope == 0 {
				return defs
			}
		case defs != nil && scope == 1 && i+1 < len(tokens):
			switch token {
			case "val", "def", "invariant", "observation", "temporal":
				if name := tokens[i+1]; name != "{" && name != "}" {
					defs[name] = token
				}
			}
		}
	}
	return defs
}

func (v validator) model(ctx context.Context, m object) error {
	if _, err := v.fields(m, "", "id kind protocol owner dir code properties faults depths inputs", "quint lean go_tests"); err != nil {
		return err
	}
	if !nonempty(m.get("protocol")) {
		return v.error("protocol", "expected a non-empty string")
	}
	if !ownerPattern.matches(m.get("owner")) {
		return v.error("owner", "expected a Dispatch issue key")
	}
	kind := m.text("kind")
	other := "quint"
	switch kind {
	case "quint":
		other = "lean"
	case "lean":
	default:
		return v.error("kind", "expected quint or lean")
	}
	if m.has(other) {
		return v.error(other, "not a field of a "+kind+" model")
	}
	dir, err := v.path(m.get("dir"), "dir", "", "directory")
	if err != nil {
		return err
	}
	readme := filepath.Join(dir, "README.md")
	v.recordPath(readme)
	if info, err := os.Lstat(readme); err != nil || !info.Mode().IsRegular() {
		return v.error("dir", "the model directory holds no regular README.md")
	}
	if err := v.code(m, dir); err != nil {
		return err
	}
	config, defs, err := v.config(m, kind, dir)
	if err != nil {
		return err
	}
	goNames, fuzz, err := v.goTests(ctx, m, kind)
	if err != nil {
		return err
	}
	props, err := v.properties(m, kind, defs, goNames)
	if err != nil {
		return err
	}
	faults, err := v.faults(ctx, m, props, dir)
	if err != nil {
		return err
	}
	facts := modelFacts{dir: dir, kind: kind, config: config, fuzz: fuzz, props: props, faults: faults}
	tests, _ := m.get("go_tests").([]any)
	for _, item := range tests {
		test := item.(object)
		if !test.has("fuzz") {
			continue
		}
		for i, p := range props {
			raw := m.get("properties").([]any)[i].(object)
			if raw.text("go_test") == test.text("name") && p.routing().ChecksAt("deep") {
				facts.deepFuzz++
				break
			}
		}
	}
	if err := v.depths(m.get("depths"), facts); err != nil {
		return err
	}
	if err := v.inputs(m, &facts); err != nil {
		return err
	}
	if kind == "quint" {
		if err := v.quintImports(m, dir); err != nil {
			return err
		}
	}
	if err := v.legs(m, facts); err != nil {
		return err
	}
	return v.budget(m.obj("depths").obj("deep"), &facts)
}

func (v validator) code(m object, dir string) error {
	location, _ := filepath.Rel(v.root, dir)
	owner := product(location)
	products := make(set)
	paths, err := v.array(m, "code", "code")
	if err != nil {
		return err
	}
	for i, path := range paths {
		field := fmt.Sprintf("code[%d]", i)
		resolved, err := v.path(path, field, "", "path")
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(v.root, resolved)
		p := product(rel)
		if owner != "" && owner != p {
			return v.error(field, "code must be under packages/"+owner+"/")
		}
		if p != "" {
			products[p] = true
		}
	}
	if len(products) > 1 && location != "tests/models/"+m.text("id") {
		return v.error("dir", "cross-product models must be under tests/models/"+m.text("id"))
	}
	return nil
}

func (v validator) config(m object, kind, dir string) (object, map[string]string, error) {
	if kind == "quint" {
		c, err := v.fields(m.get(kind), kind, "main module tests", "test_backend")
		if err != nil {
			return c, nil, err
		}
		if c.has("test_backend") && !slices.Contains([]string{"rust", "typescript"}, c.text("test_backend")) {
			return c, nil, v.error("quint.test_backend", "expected rust or typescript")
		}
		defs, err := v.quintMain((Search{}).Entry(entryConfig(c), "", Property{}), kind, dir)
		if err != nil {
			return c, nil, err
		}
		tests, err := v.array(c, "tests", "quint.tests")
		if err != nil {
			return c, nil, err
		}
		for i, path := range tests {
			if _, err := v.path(path, fmt.Sprintf("quint.tests[%d]", i), dir, "file"); err != nil {
				return c, nil, err
			}
		}
		return c, defs, nil
	}
	c, err := v.fields(m.get(kind), kind, "exe proofs axioms_script exe_env", "")
	if err != nil {
		return c, nil, err
	}
	if !binaryPattern.matches(c.get("exe")) {
		return c, nil, v.error("lean.exe", "expected a binary name")
	}
	proofs, err := v.path(c.get("proofs"), "lean.proofs", dir, "file")
	if err != nil {
		return c, nil, err
	}
	source, err := ReadSource(proofs)
	if err != nil {
		return c, nil, v.error("lean.proofs", err.Error())
	}
	defs := make(map[string]string)
	for _, match := range theorem.FindAllSubmatch(source, -1) {
		defs[string(match[1])] = "theorem"
	}
	if _, err := v.path(c.get("axioms_script"), "lean.axioms_script", "", "file"); err != nil {
		return c, nil, err
	}
	if !identPattern.matches(c.get("exe_env")) {
		return c, nil, v.error("lean.exe_env", "expected an environment variable name")
	}
	return c, defs, nil
}

func (v validator) goTests(ctx context.Context, m object, kind string) (set, int, error) {
	names := make(set)
	fuzz := 0
	tests, err := v.optionalArray(m, "go_tests", "go_tests")
	if err != nil {
		return nil, 0, err
	}
	for i, item := range tests {
		field := fmt.Sprintf("go_tests[%d]", i)
		test, err := v.fields(item, field, "name module package run", "fuzz tags postgres parallel")
		if err != nil {
			return nil, 0, err
		}
		if err := v.unique(test.get("name"), names, field+".name", pattern{}); err != nil {
			return nil, 0, err
		}
		module, err := v.path(test.get("module"), field+".module", "", "directory")
		if err != nil {
			return nil, 0, err
		}
		modFile := filepath.Join(module, "go.mod")
		v.recordPath(modFile)
		if !fileKind(modFile, "file") {
			return nil, 0, v.error(field+".module", "directory has no go.mod")
		}
		uses := v.workUses
		if uses == nil {
			uses = func() ([]string, error) { return workUses(ctx, v.root) }
		}
		if err := linkedMember(v.root, test.text("module"), uses); err != nil {
			return nil, 0, v.error(field+".module", err.Error())
		}
		if _, err := v.path(test.get("package"), field+".package", module, "directory"); err != nil {
			return nil, 0, err
		}
		if strings.HasPrefix(test.text("package"), "-") {
			return nil, 0, v.error(field+".package", "expected a Go package path")
		}
		if !nonempty(test.get("run")) {
			return nil, 0, v.error(field+".run", "expected a non-empty string")
		}
		if test.has("postgres") && test.get("postgres") != true {
			return nil, 0, v.error(field+".postgres", "expected true")
		}
		if test.has("parallel") {
			// positive() accepts [1-9][0-9]* alone, so only a value too large
			// for an int is left to refuse here.
			if _, err := strconv.Atoi(number(test, "parallel").String()); !positive(test.get("parallel")) || err != nil {
				return nil, 0, v.error(field+".parallel", "expected a positive integer")
			}
		}
		if test.has("fuzz") {
			if kind != "lean" {
				return nil, 0, v.error(field+".fuzz", "only Lean models can fuzz Go tests")
			}
			if !fuzzPattern.matches(test.get("fuzz")) {
				return nil, 0, v.error(field+".fuzz", "expected a Go fuzz target name")
			}
			fuzz++
		}
		tags, err := v.optionalArray(test, "tags", field+".tags")
		if err != nil {
			return nil, 0, err
		}
		for j, tag := range tags {
			if !tagPattern.matches(tag) {
				return nil, 0, v.error(fmt.Sprintf("%s.tags[%d]", field, j), "expected a Go build tag")
			}
		}
	}
	return names, fuzz, nil
}

type property struct {
	name, kind, stage, timeout string
	temporal, goTest           bool
	depths                     []string
}
type fault struct {
	name, violates, stage, timeout string
	tests                          []string
}

func (p property) routing() Property {
	goTest := ""
	if p.goTest {
		goTest = "go"
	}
	return Property{Name: p.name, Kind: p.kind, Temporal: p.temporal, GoTest: goTest, Stage: p.stage, Depths: p.depths}
}

func (f fault) routing() Fault {
	return Fault{Name: f.name, Violates: f.violates, Stage: f.stage, Timeout: f.timeout, Tests: f.tests}
}

func (v validator) properties(m object, kind string, defs map[string]string, goNames set) ([]property, error) {
	items, err := v.array(m, "properties", "properties")
	if err != nil {
		return nil, err
	}
	names, used := make(set), make(set)
	var props []property
	for i, item := range items {
		field := fmt.Sprintf("properties[%d]", i)
		p, err := v.fields(item, field, "name kind", "go_test theorem temporal stage depths timeout")
		if err != nil {
			return nil, err
		}
		if err := v.unique(p.get("name"), names, field+".name", identPattern); err != nil {
			return nil, err
		}
		prop := property{name: p.text("name"), kind: p.text("kind"), goTest: p.has("go_test")}
		if p.has("depths") {
			values, ok := p.get("depths").([]any)
			seen := make(set)
			valid := ok && len(values) > 0
			for _, value := range values {
				name, ok := value.(string)
				if !ok || (name != "ci" && name != "deep") || seen[name] {
					valid = false
				}
				seen[name] = true
				prop.depths = append(prop.depths, name)
			}
			if !valid {
				return nil, v.error(field+".depths", "expected a non-empty list of distinct depths, ci and deep")
			}
		}
		if !slices.Contains([]string{"hold", "violate", "witness"}, prop.kind) {
			return nil, v.error(field+".kind", "expected hold, violate or witness")
		}
		switch {
		case prop.goTest:
			if prop.kind != "hold" {
				return nil, v.error(field+".go_test", "only hold properties can name a Go test")
			}
			if !goNames[p.text("go_test")] {
				return nil, v.error(field+".go_test", "must name one of this model’s go_tests")
			}
			used[p.text("go_test")] = true
			if p.has("theorem") {
				return nil, v.error(field+".theorem", "a Go property does not name a theorem")
			}
		case kind == "lean":
			parts := strings.Split(p.text("theorem"), ".")
			if !theoremPattern.matches(p.get("theorem")) || defs[parts[len(parts)-1]] == "" {
				return nil, v.error(field+".theorem", "must name a theorem of lean.proofs")
			}
			if prop.kind != "hold" {
				return nil, v.error(field+".kind", "a Lean theorem must be a hold property")
			}
		default:
			if p.has("theorem") {
				return nil, v.error(field+".theorem", "a Quint property does not name a theorem")
			}
			if defs[prop.name] == "" {
				return nil, v.error(field+".name", "no such definition in the main module")
			}
		}
		if p.has("temporal") {
			var ok bool
			prop.temporal, ok = p.get("temporal").(bool)
			if !ok || kind != "quint" || prop.goTest {
				return nil, v.error(field+".temporal", "expected a boolean on a Quint property")
			}
			if prop.temporal && prop.kind == "witness" {
				return nil, v.error(field+".temporal", "a witness must be a state observation")
			}
		}
		if p.has("stage") {
			prop.stage = p.text("stage")
			switch {
			case prop.stage == "inductive":
				if kind != "quint" || prop.goTest || prop.kind != "hold" || prop.temporal {
					return nil, v.error(field+".stage", "inductive decides only a non-temporal hold of a Quint definition")
				}
			case !slices.Contains(searchStages, prop.stage) || kind != "quint" || prop.goTest || prop.temporal && prop.stage == "simulate":
				return nil, v.error(field+".stage", "expected simulate, exhaustive or inductive on a Quint definition, exhaustive for a temporal one")
			}
		}
		if kind == "quint" && !prop.goTest {
			declared := defs[prop.name] == "temporal"
			if declared && !prop.temporal {
				return nil, v.error(field+".temporal", "must be true for a temporal declaration")
			}
			if !declared && prop.temporal {
				return nil, v.error(field+".temporal", "must not be true for a non-temporal declaration")
			}
		}
		if p.has("timeout") {
			switch {
			case prop.goTest || kind != "quint":
				return nil, v.error(field+".timeout", "a Go or Lean property has no TLC run")
			case prop.stage == "simulate":
				return nil, v.error(field+".timeout", "a property checked only in simulate has no TLC run")
			case prop.stage == "inductive":
				return nil, v.error(field+".timeout", "an inductive hold has no TLC run; depths.<depth>.inductive.timeout bounds its check")
			case prop.kind == "hold" && !prop.temporal:
				return nil, v.error(field+".timeout", "the hold properties share one run, whose bound is depths.<depth>.exhaustive.timeouts.hold")
			}
			prop.timeout = p.text("timeout")
			if duration(prop.timeout) <= 0 {
				return nil, v.error(field+".timeout", "expected a positive Go duration")
			}
		}
		props = append(props, prop)
	}
	if len(props) == 0 {
		return nil, v.error("properties", "at least one property is required")
	}
	if len(used) != len(goNames) {
		return nil, v.error("go_tests", "each Go test must be named by a property")
	}
	return props, nil
}

func (v validator) faults(ctx context.Context, m object, props []property, dir string) ([]fault, error) {
	items, err := v.array(m, "faults", "faults")
	if err != nil {
		return nil, err
	}
	eligible, names := make(set), make(set)
	for _, p := range props {
		if p.kind != "violate" {
			eligible[p.name] = true
		}
	}
	var faults []fault
	for i, item := range items {
		field := fmt.Sprintf("faults[%d]", i)
		f, err := v.fields(item, field, "name patch violates", "stage timeout tests")
		if err != nil {
			return nil, err
		}
		if err := v.unique(f.get("name"), names, field+".name", pattern{}); err != nil {
			return nil, err
		}
		name := f.text("violates")
		if !eligible[name] {
			return nil, v.error(field+".violates", "must name a hold or witness property of this model")
		}
		p := props[slices.IndexFunc(props, func(p property) bool { return p.name == name })]
		var tests []string
		if f.has("tests") {
			if tests, err = v.faultTests(m, f, field, dir, p); err != nil {
				return nil, err
			}
		} else if p.kind == "witness" && p.stage == "simulate" {
			return nil, v.error(field+".violates", "witness fault "+f.text("name")+" requires exhaustive, but property "+name+" permits only simulate")
		}
		if f.has("stage") {
			stage := f.text("stage")
			if !slices.Contains(searchStages, stage) || m.text("kind") != "quint" {
				return nil, v.error(field+".stage", "expected simulate or exhaustive, on a Quint model")
			}
			if p.goTest {
				return nil, v.error(field+".stage", "a Go property runs in go-tests, not simulate or exhaustive")
			}
			if p.kind == "witness" && stage == "simulate" {
				return nil, v.error(field+".stage", "witness fault "+f.text("name")+" requires exhaustive to establish that "+name+" is unreachable; simulate cannot decide it")
			}
			bound := p.stage
			if p.temporal {
				bound = "exhaustive"
			}
			if bound == "inductive" {
				bound = "" // The search stages search an inductive hold's faults.
			}
			if bound != "" && bound != stage {
				return nil, v.error(field+".stage", name+" is checked only in the "+bound+" stage, and a fault runs only in a stage that checks its property")
			}
		}
		if f.has("timeout") {
			if m.text("kind") != "quint" || p.goTest || p.stage == "simulate" || f.text("stage") == "simulate" {
				return nil, v.error(field+".timeout", "this fault has no TLC run")
			}
			if duration(f.text("timeout")) <= 0 {
				return nil, v.error(field+".timeout", "expected a positive Go duration")
			}
		}
		path, err := v.path(f.get("patch"), field+".patch", "", "file")
		if err != nil {
			return nil, err
		}
		targets, err := PatchPaths(path)
		if err != nil {
			return nil, v.error(field+".patch", err.Error())
		}
		if v.record != nil {
			for target := range targets {
				v.record(filepath.Clean(target))
			}
		}
		if refusal := AbsoluteLinkRefusal(v.root, targets); refusal != "" {
			return nil, v.error(field+".patch", refusal)
		}
		if err := v.checkPatch(ctx, path); err != nil {
			return nil, v.error(field+".patch", err.Error())
		}
		faults = append(faults, fault{name: f.text("name"), violates: name, stage: f.text("stage"), timeout: f.text("timeout"), tests: tests})
	}
	return faults, nil
}

// faultTests checks a test-stage fault's tests: Quint runs declared in the model's quint.tests,
// which the test stage runs on the patched model. Such a fault has no search, so no stage or
// timeout.
func (v validator) faultTests(m object, f object, field, dir string, p property) ([]string, error) {
	if m.text("kind") != "quint" || p.goTest {
		return nil, v.error(field+".tests", "a fault with tests runs the Quint tests of a Quint property")
	}
	for _, key := range []string{"stage", "timeout"} {
		if f.has(key) {
			return nil, v.error(field+"."+key, "a fault with tests runs in the test stage, with no search to bound")
		}
	}
	items, err := v.array(f, "tests", field+".tests")
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, v.error(field+".tests", "expected a non-empty array")
	}
	declared := make(set)
	files, _ := m.obj("quint").get("tests").([]any)
	for _, file := range files {
		path, ok := file.(string)
		if !ok {
			continue
		}
		source, err := ReadSource(filepath.Join(dir, path))
		if err != nil {
			return nil, v.error("quint.tests", err.Error())
		}
		for name := range QuintRuns(source) {
			declared[name] = true
		}
	}
	seen := make(set)
	tests := make([]string, 0, len(items))
	for j, item := range items {
		if err := v.unique(item, seen, fmt.Sprintf("%s.tests[%d]", field, j), identPattern); err != nil {
			return nil, err
		}
		name := item.(string)
		if !declared[name] {
			return nil, v.error(fmt.Sprintf("%s.tests[%d]", field, j), name+" is not a run declared in quint.tests")
		}
		tests = append(tests, name)
	}
	return tests, nil
}

// QuintRuns names the runs that Quint source declares at the top level of its modules. Like
// quintDefinitions, it reads declarations offline and is no substitute for Quint's parser.
func QuintRuns(source []byte) map[string]bool {
	tokens := quintTokens.FindAllString(quintComments.ReplaceAllString(string(source), " "), -1)
	runs, scope := map[string]bool{}, 0
	for i, token := range tokens {
		switch {
		case token == "{":
			scope++
		case token == "}":
			scope--
		case scope == 1 && token == "run" && i+1 < len(tokens) && identPattern.matches(tokens[i+1]):
			runs[tokens[i+1]] = true
		}
	}
	return runs
}

func (v validator) checkPatch(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, v.git, "apply", "--check", "-p1", path)
	cmd.Dir = v.root
	cmd.WaitDelay = time.Second
	_, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("patch does not apply: %s", OneLine(string(exit.Stderr)))
	}
	return err
}

func (v validator) inputs(m object, facts *modelFacts) error {
	inputs, err := v.array(m, "inputs", "inputs")
	if err != nil {
		return err
	}
	families := make(set)
	for i, item := range inputs {
		field := fmt.Sprintf("inputs[%d]", i)
		if in, ok := item.(object); ok && (in.has("family") || in.text("use") == "tlc-main") {
			if err := v.family(in, facts.kind, field, families); err != nil {
				return err
			}
			facts.familyTimeout.Add(&facts.familyTimeout, big.NewInt(int64(duration(in.get("timeout")))))
			continue
		}
		in, err := v.fields(item, field, "path depth use", "")
		if err != nil {
			return err
		}
		mode := "path"
		switch in.text("use") {
		case "quint-test":
			if facts.kind != "quint" {
				return v.error(field+".use", "quint-test needs a Quint model")
			}
			mode = "file"
		case "go-test-data":
		default:
			return v.error(field+".use", "expected quint-test or go-test-data")
		}
		if _, err := v.path(in.get("path"), field+".path", "", mode); err != nil {
			return err
		}
		if !slices.Contains([]string{"ci", "deep"}, in.text("depth")) {
			return v.error(field+".depth", "expected ci or deep")
		}
	}
	return nil
}

// OutsideImport is a Quint import of a file outside a model's directory: the importing file, the
// import as written, and the imported file, both relative to the repository root.
type OutsideImport struct{ From, Spec, Path string }

// QuintImportsOutside lists each Quint file outside dir that a Quint file under dir imports, and
// each file those import in turn, in the order found. A file it cannot read imports nothing.
func QuintImportsOutside(root, dir string) ([]OutsideImport, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && strings.HasSuffix(path, ".qnt") {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var imports []OutsideImport
	seen := make(set)
	for len(files) > 0 {
		file := files[0]
		files = files[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		source, err := ReadSource(file)
		if err != nil {
			continue
		}
		for _, match := range quintImport.FindAllStringSubmatch(string(source), -1) {
			if match[1] == "" {
				continue
			}
			target := filepath.Join(filepath.Dir(file), match[1])
			if !strings.HasSuffix(target, ".qnt") {
				target += ".qnt"
			}
			if Within(dir, target) {
				continue
			}
			from, _ := filepath.Rel(root, file)
			rel, _ := filepath.Rel(root, target)
			imports = append(imports, OutsideImport{From: from, Spec: match[1], Path: rel})
			files = append(files, target)
		}
	}
	return imports, nil
}

// quintImports refuses a Quint import from outside the model's directory that no inputs entry
// names, since a check's scratch tree holds the directory and those files alone.
func (v validator) quintImports(m object, dir string) error {
	declared := make(set)
	inputs, _ := m.get("inputs").([]any)
	for _, item := range inputs {
		if in, ok := item.(object); ok && !in.has("family") && in.text("use") != "tlc-main" {
			declared[filepath.Clean(in.text("path"))] = true
		}
	}
	imports, err := QuintImportsOutside(v.root, dir)
	if err != nil {
		return v.error("dir", err.Error())
	}
	for _, imp := range imports {
		if !declared[imp.Path] {
			return v.error("inputs", fmt.Sprintf("%s imports %q from outside the model directory, and no inputs entry names %s", imp.From, imp.Spec, imp.Path))
		}
		v.recordPath(filepath.Join(v.root, imp.Path))
	}
	return nil
}
