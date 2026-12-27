package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	buildpb "github.com/bazelbuild/buildtools/build_proto"
	"github.com/bazelbuild/buildtools/labels"
	"github.com/bazelbuild/buildtools/lang"
	"github.com/bazelbuild/buildtools/tables"
	"golang.org/x/mod/modfile"
)

var (
	nativeClockFullIndex  = regexp.MustCompile(`^index ([0-9a-f]{40}|[0-9a-f]{64})\.\.([0-9a-f]{40}|[0-9a-f]{64}) (100644|100755)$`)
	nativeClockPatchHunk  = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$`)
	nativeClockQuotedPath = regexp.MustCompile(`^"([^"\\]|\\([abfnrtv\\"]|[0-3][0-7]{2}))*"$`)
	nativeClockFoldedPath = regexp.MustCompile(`github\.com/sjawhar/(envoy|legion/daemon|legion/tools)|census`)
	nativeClockDirective  = regexp.MustCompile(`^#\s*gazelle:(\w+)\s*(.*?)\s*$`)
	nativeClockLocation   = regexp.MustCompile(`\$\((?:location|locations|execpath|execpaths|rootpath|rootpaths|rlocationpath|rlocationpaths)\s+([^)]+)\)`)
)

type nativeClockProtectedItem struct {
	owner, kind, value string
	line               int
}

const (
	nativeClockElement = iota
	nativeClockDictKey
	nativeClockDictValue
)

var nativeClockFields = []string{"name", "visibility", "default_visibility"}

var nativeClockGoAttributes = map[string]buildpb.Attribute_Discriminator{
	"basename":           buildpb.Attribute_STRING,
	"cdeps":              buildpb.Attribute_LABEL_LIST,
	"clinkopts":          buildpb.Attribute_STRING_LIST,
	"copts":              buildpb.Attribute_STRING_LIST,
	"cppopts":            buildpb.Attribute_STRING_LIST,
	"cxxopts":            buildpb.Attribute_STRING_LIST,
	"data":               buildpb.Attribute_LABEL_LIST,
	"deps":               buildpb.Attribute_LABEL_LIST,
	"embed":              buildpb.Attribute_LABEL_LIST,
	"embedsrcs":          buildpb.Attribute_LABEL_LIST,
	"env":                buildpb.Attribute_STRING_DICT,
	"env_inherit":        buildpb.Attribute_STRING_LIST,
	"gc_goopts":          buildpb.Attribute_STRING_LIST,
	"gc_linkopts":        buildpb.Attribute_STRING_LIST,
	"goarch":             buildpb.Attribute_STRING,
	"goos":               buildpb.Attribute_STRING,
	"gotags":             buildpb.Attribute_STRING_LIST,
	"importmap":          buildpb.Attribute_STRING,
	"importpath":         buildpb.Attribute_STRING,
	"importpath_aliases": buildpb.Attribute_STRING_LIST,
	"linkmode":           buildpb.Attribute_STRING,
	"msan":               buildpb.Attribute_STRING,
	"out":                buildpb.Attribute_STRING,
	"pgoprofile":         buildpb.Attribute_LABEL,
	"pure":               buildpb.Attribute_STRING,
	"race":               buildpb.Attribute_STRING,
	"rundir":             buildpb.Attribute_STRING,
	"srcs":               buildpb.Attribute_LABEL_LIST,
	"static":             buildpb.Attribute_STRING,
	"x_defs":             buildpb.Attribute_STRING_DICT,
}

var nativeClockBunAttributes = map[string]buildpb.Attribute_Discriminator{
	"before":      buildpb.Attribute_STRING,
	"bun_args":    buildpb.Attribute_STRING_LIST,
	"command":     buildpb.Attribute_STRING_LIST,
	"data":        buildpb.Attribute_LABEL_LIST,
	"directory":   buildpb.Attribute_STRING,
	"env":         buildpb.Attribute_STRING_DICT,
	"env_inherit": buildpb.Attribute_STRING_LIST,
	"script":      buildpb.Attribute_STRING,
	"srcs":        buildpb.Attribute_LABEL_LIST,
	"tags":        buildpb.Attribute_STRING_LIST,
}

var nativeClockShTestAttributes = map[string]buildpb.Attribute_Discriminator{
	"args":        buildpb.Attribute_STRING_LIST,
	"data":        buildpb.Attribute_LABEL_LIST,
	"env":         buildpb.Attribute_STRING_DICT,
	"env_inherit": buildpb.Attribute_STRING_LIST,
	"srcs":        buildpb.Attribute_LABEL_LIST,
	"tags":        buildpb.Attribute_STRING_LIST,
}

var nativeClockShellAttributes = map[string]buildpb.Attribute_Discriminator{
	"args":        buildpb.Attribute_STRING_LIST,
	"command":     buildpb.Attribute_STRING_LIST,
	"data":        buildpb.Attribute_LABEL_LIST,
	"deadline":    buildpb.Attribute_STRING,
	"directory":   buildpb.Attribute_STRING,
	"env":         buildpb.Attribute_STRING_DICT,
	"env_inherit": buildpb.Attribute_STRING_LIST,
	"parts":       buildpb.Attribute_STRING,
	"src":         buildpb.Attribute_LABEL,
	"tags":        buildpb.Attribute_STRING_LIST,
}

var nativeClockGoRules = map[string]map[string]buildpb.Attribute_Discriminator{
	"go_library":   nativeClockGoAttributes,
	"go_binary":    nativeClockGoAttributes,
	"go_test":      nativeClockGoAttributes,
	"go_test_part": nativeClockGoAttributes,
}

var nativeClockLoadedRules = map[string]map[string]map[string]buildpb.Attribute_Discriminator{
	"@rules_go//go:def.bzl":           nativeClockGoRules,
	"@rules_shell//shell:sh_test.bzl": {"sh_test": nativeClockShTestAttributes},
	"//bazel/go:defs.bzl":             nativeClockGoRules,
	"//bazel/bun:defs.bzl":            {"bun_test": nativeClockBunAttributes, "bun_script_test": nativeClockBunAttributes},
	"//bazel/sh:defs.bzl":             {"harness_test": nativeClockShellAttributes, "step_test": nativeClockShellAttributes, "job_steps_test": nativeClockShellAttributes},
}

type nativeClockRole uint8

const (
	nativeClockLabelRole nativeClockRole = 1 << iota
	nativeClockDirectiveRole
	nativeClockFirstFieldRole
)

type nativeClockReceiverKey struct {
	scope build.Expr
	name  string
}

type nativeClockKeywordKey struct {
	def      *build.DefStmt
	keyword  string
	position int
}

type nativeClockFieldAccess struct {
	receiver build.Expr
	field    string
}

type nativeClockBoundExpr struct {
	expr  build.Expr
	scope build.Expr
}

type nativeClockDictMode uint8

const (
	nativeClockDictNormal nativeClockDictMode = iota
	nativeClockDictSelect
	nativeClockDictLookup
)

type nativeClockScope struct {
	file           string
	parsed         *build.File
	symbols        map[string]map[string]buildpb.Attribute_Discriminator
	defs           map[string]*build.DefStmt
	bindings       map[build.Expr]map[string][]build.Expr
	stacks         map[build.Expr][]build.Expr
	owners         map[build.Expr]string
	paramCache     map[*build.DefStmt]map[string][3]nativeClockRole
	paramActive    map[*build.DefStmt]bool
	bagCache       map[nativeClockReceiverKey]nativeClockReceiver
	bagActive      map[nativeClockReceiverKey]bool
	keywordCache   map[nativeClockKeywordKey]nativeClockRole
	keywordActive  map[nativeClockKeywordKey]bool
	cycleHits      int
	selectDefaults map[*build.StringExpr]bool
}

type nativeClockMeaning struct {
	roles [3]nativeClockRole
	bag   *nativeClockReceiver
}

type nativeClockProjection struct {
	expr       build.Expr
	at         build.Expr
	scope      build.Expr
	owner      string
	meaning    nativeClockMeaning
	structural bool
	dictMode   nativeClockDictMode
}

type nativeClockField struct {
	kind, attr string
}

type nativeClockReceiver struct {
	bag    bool
	bags   []string
	fields []nativeClockField
}
type nativeClockDirectiveLabel struct {
	key, label string
}

func nativeClockPatchProblems(diff string) []string {
	if diff == "" {
		return []string{"patch:1: missing git diff"}
	}
	if !strings.HasSuffix(diff, "\n") {
		return []string{"patch:1: truncated git diff"}
	}
	lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	var problems []string
	seen := map[string]bool{}
	for first := 0; first < len(lines); {
		last := first + 1
		for last < len(lines) && !strings.HasPrefix(lines[last], "diff --git ") {
			last++
		}
		file, versions, err := nativeClockPatchFiles(lines[first:last])
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s:1: %v", file, err))
		} else if seen[file] {
			problems = append(problems, file+":1: repeated git diff path")
		} else {
			seen[file] = true
			var items [2][]nativeClockProtectedItem
			valid := true
			for side := range versions {
				items[side], err = nativeClockProtectedItems(file, versions[side])
				if err != nil {
					problems = append(problems, fmt.Sprintf("%s:1: cannot parse file version %d: %v", file, side+1, err))
					valid = false
				}
			}
			if valid {
				if problem := nativeClockCompareItems(file, items[0], items[1]); problem != "" {
					problems = append(problems, problem)
				}
			}
		}
		first = last
	}
	return problems
}

func nativeClockPatchFiles(section []string) (string, [2][]byte, error) {
	file := "patch"
	var versions [2][]byte
	fail := func(reason string) (string, [2][]byte, error) {
		return file, versions, fmt.Errorf("%s", reason)
	}
	if len(section) == 0 || !strings.HasPrefix(section[0], "diff --git ") {
		return fail("expected git diff header")
	}
	files, err := nativeClockDiffPaths(section[0])
	if err != nil {
		return fail(err.Error())
	}
	file = files[0]
	if files[0] != files[1] {
		return fail("only existing-file edits are permitted")
	}
	if nativeClockFileKind(file) == "" {
		return fail("not a BUILD, module, .bzl or Go file")
	}
	if len(section) < 6 {
		return fail("missing full-file text diff")
	}
	index := nativeClockFullIndex.FindStringSubmatch(section[1])
	if index == nil || len(index[1]) != len(index[2]) || strings.Trim(index[1], "0") == "" || strings.Trim(index[2], "0") == "" {
		return fail("expected full nonzero blob ids and an unchanged regular-file mode")
	}
	for side, prefix := range []string{"--- ", "+++ "} {
		value, ok := strings.CutPrefix(section[2+side], prefix)
		if !ok {
			return fail("missing or malformed file header")
		}
		name, err := nativeClockPatchPath(strings.TrimSuffix(value, "\t"), []string{"a/", "b/"}[side])
		if err != nil || name != file {
			return fail("inconsistent git diff paths")
		}
	}
	var counts, remaining [2]int
	var ended [2]bool
	previous, hunks, changed := uint8(0), 0, false
	for _, line := range section[4:] {
		if strings.HasPrefix(line, "@@ ") {
			if remaining != [2]int{} || hunks > 0 && !changed {
				return fail("incomplete git diff hunk or hunk without a change")
			}
			match := nativeClockPatchHunk.FindStringSubmatch(line)
			if match == nil {
				return fail("malformed git diff hunk header")
			}
			for side := range 2 {
				start, err := strconv.Atoi(match[1+2*side])
				if err != nil {
					return fail("invalid git diff hunk start")
				}
				count := 1
				if match[2+2*side] != "" {
					count, err = strconv.Atoi(match[2+2*side])
					if err != nil {
						return fail("invalid git diff hunk count")
					}
				}
				want := counts[side] + 1
				if count == 0 {
					want--
				}
				if start != want {
					return fail("hunk omits or overlaps file content")
				}
				remaining[side] = count
			}
			if remaining == [2]int{} {
				return fail("empty git diff hunk")
			}
			hunks++
			changed = false
			previous = 0
			continue
		}
		if line == `\ No newline at end of file` {
			if previous == 0 {
				return fail("misplaced newline marker")
			}
			for side := range 2 {
				if previous&(1<<side) != 0 {
					versions[side] = versions[side][:len(versions[side])-1]
					ended[side] = true
				}
			}
			previous = 0
			continue
		}
		if hunks == 0 || line == "" || line[0] != ' ' && line[0] != '-' && line[0] != '+' {
			return fail("unsupported git diff content or metadata")
		}
		previous = 0
		changed = changed || line[0] != ' '
		for side := range 2 {
			if side == 0 && line[0] == '+' || side == 1 && line[0] == '-' {
				continue
			}
			if remaining[side] == 0 || ended[side] {
				return fail("hunk exceeds its count or continues after end of file")
			}
			remaining[side]--
			counts[side]++
			versions[side] = append(versions[side], line[1:]...)
			versions[side] = append(versions[side], '\n')
			previous |= 1 << side
		}
	}
	if hunks == 0 || !changed || remaining != [2]int{} {
		return fail("missing change or incomplete git diff hunk")
	}
	for side, data := range versions {
		if bytes.IndexByte(data, 0) >= 0 {
			return fail("binary file content is not permitted")
		}
		var got string
		header := []byte(fmt.Sprintf("blob %d\x00", len(data)))
		if len(index[1+side]) == 40 {
			hash := sha1.New()
			hash.Write(header)
			hash.Write(data)
			got = fmt.Sprintf("%x", hash.Sum(nil))
		} else {
			hash := sha256.New()
			hash.Write(header)
			hash.Write(data)
			got = fmt.Sprintf("%x", hash.Sum(nil))
		}
		if got != index[1+side] {
			return fail(fmt.Sprintf("file version %d does not match its complete Git blob id", side+1))
		}
	}
	return file, versions, nil
}

func nativeClockDiffPaths(header string) ([2]string, error) {
	value := strings.TrimPrefix(header, "diff --git ")
	var paths, renamed [2]string
	matches, renames := 0, 0
	for i := range len(value) {
		if value[i] != ' ' {
			continue
		}
		from, fromErr := nativeClockPatchPath(value[:i], "a/")
		to, toErr := nativeClockPatchPath(value[i+1:], "b/")
		if fromErr != nil || toErr != nil {
			continue
		}
		if from != to {
			renamed = [2]string{from, to}
			renames++
			continue
		}
		paths = [2]string{from, to}
		matches++
	}
	if matches == 1 {
		return paths, nil
	}
	if matches == 0 && renames == 1 {
		return renamed, nil
	}
	return [2]string{}, fmt.Errorf("git diff header does not identify two consistent paths: %s", header)
}

func nativeClockPatchPath(value, prefix string) (string, error) {
	file := value
	if strings.HasPrefix(value, `"`) {
		if !nativeClockQuotedPath.MatchString(value) {
			return "", fmt.Errorf("invalid quoted git diff path: %s", value)
		}
		var err error
		file, err = strconv.Unquote(value)
		if err != nil {
			return "", fmt.Errorf("invalid quoted git diff path %s: %w", value, err)
		}
	} else if strings.ContainsAny(value, "\"\\\t\r\n") {
		return "", fmt.Errorf("unquoted git diff path: %s", value)
	}
	file, ok := strings.CutPrefix(file, prefix)
	if !ok || file == "" || path.IsAbs(file) || path.Clean(file) != file || file == ".." || strings.HasPrefix(file, "../") || strings.ContainsRune(file, 0) {
		return "", fmt.Errorf("invalid git diff path: %s", value)
	}
	return file, nil
}

func nativeClockFileKind(file string) string {
	switch base := path.Base(file); {
	case base == "BUILD.bazel" || base == "BUILD" || strings.HasSuffix(base, ".bzl") || base == "MODULE.bazel":
		return "build"
	case base == "go.mod" || base == "go.work":
		return "module"
	case base == "go.sum" || base == "go.work.sum":
		return "sum"
	case strings.HasSuffix(base, ".go"):
		return "go"
	}
	return ""
}

func nativeClockCompareItems(file string, before, after []nativeClockProtectedItem) string {
	equal := func(a, b nativeClockProtectedItem) bool {
		return a.owner == b.owner && a.kind == b.kind && a.value == b.value
	}
	for i := range max(len(before), len(after)) {
		if i < len(before) && i < len(after) && equal(before[i], after[i]) {
			continue
		}
		var item nativeClockProtectedItem
		side := "new"
		if i >= len(after) || i+1 < len(before) && equal(before[i+1], after[i]) {
			item, side = before[i], "old"
		} else {
			item = after[i]
		}
		return fmt.Sprintf("%s:%d: %s version changes protected %s owned by %s", file, item.line, side, item.kind, item.owner)
	}
	return ""
}

func nativeClockProtectedItems(file string, data []byte) ([]nativeClockProtectedItem, error) {
	switch nativeClockFileKind(file) {
	case "build":
		return nativeClockBuildItems(file, data)
	case "go":
		return nativeClockGoItems(file, data)
	case "module":
		return nativeClockModuleItems(file, data)
	case "sum":
		var items []nativeClockProtectedItem
		for i, text := range strings.Split(string(data), "\n") {
			fields := strings.Fields(text)
			if len(fields) == 0 {
				continue
			}
			if len(fields) != 3 || !strings.HasPrefix(fields[2], "h1:") || len(fields[2]) == 3 {
				return nil, fmt.Errorf("line %d: malformed module checksum entry", i+1)
			}
			if nativeClockHasFoldedPath(fields[0]) {
				items = append(items, nativeClockProtectedItem{"sum:" + fields[0], "folded module checksum", strings.Join(fields, " "), i + 1})
			}
		}
		return items, nil
	}
	return nil, fmt.Errorf("unsupported file kind")
}

func nativeClockHasFoldedPath(value string) bool {
	for _, at := range nativeClockFoldedPath.FindAllStringIndex(value, -1) {
		boundary := func(c byte) bool {
			return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./-", rune(c))
		}
		if strings.HasPrefix(value[at[0]:], "census") && at[0] > 0 && boundary(value[at[0]-1]) {
			continue
		}
		if at[1] == len(value) || value[at[1]] == '/' || !boundary(value[at[1]]) {
			return true
		}
	}
	return false
}

func nativeClockModuleItems(file string, data []byte) ([]nativeClockProtectedItem, error) {
	var syntax *modfile.FileSyntax
	if path.Base(file) == "go.work" {
		parsed, err := modfile.ParseWork(file, data, nil)
		if err != nil {
			return nil, err
		}
		syntax = parsed.Syntax
	} else {
		parsed, err := modfile.Parse(file, data, nil)
		if err != nil {
			return nil, err
		}
		syntax = parsed.Syntax
	}
	var items []nativeClockProtectedItem
	record := func(kind string, line *modfile.Line, fields []string) {
		decoded := make([]string, len(fields))
		for i, field := range fields {
			decoded[i] = field
			if strings.HasPrefix(field, `"`) {
				decoded[i], _ = strconv.Unquote(field)
			}
		}
		if kind == "module" || kind == "replace" || kind == "tool" || slices.ContainsFunc(decoded, nativeClockHasFoldedPath) {
			items = append(items, nativeClockProtectedItem{kind, "module directive", strings.Join(decoded, "\x00"), line.Start.Line})
		}
	}
	comments := func(group *modfile.Comments) {
		for _, list := range [][]modfile.Comment{group.Before, group.Suffix, group.After} {
			for _, comment := range list {
				for _, value := range nativeClockFoldedReferences(comment.Token) {
					items = append(items, nativeClockProtectedItem{"file/comment", "folded module path", value, comment.Start.Line})
				}
			}
		}
	}
	comments(&syntax.Comments)
	for _, stmt := range syntax.Stmt {
		comments(stmt.Comment())
		switch stmt := stmt.(type) {
		case *modfile.Line:
			record(stmt.Token[0], stmt, stmt.Token[1:])
		case *modfile.LineBlock:
			for _, line := range stmt.Line {
				comments(line.Comment())
				record(stmt.Token[0], line, line.Token)
			}
			comments(&stmt.LParen.Comments)
			comments(&stmt.RParen.Comments)
		}
	}
	slices.SortStableFunc(items, func(a, b nativeClockProtectedItem) int { return a.line - b.line })
	return items, nil
}

func nativeClockBuildValue(expr build.Expr) string {
	if expr == nil {
		return "nil"
	}
	if paren, ok := expr.(*build.ParenExpr); ok {
		return nativeClockBuildValue(paren.X)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%T(", expr)
	switch value := expr.(type) {
	case *build.Ident:
		out.WriteString(strconv.Quote(value.Name))
	case *build.StringExpr:
		out.WriteString(strconv.Quote(value.Value))
	case *build.TypedIdent:
		out.WriteString(nativeClockBuildValue(value.Ident))
		out.WriteString(nativeClockBuildValue(value.Type))
	case *build.LiteralExpr:
		out.WriteString(value.Token)
	case *build.DotExpr:
		out.WriteString(strconv.Quote(value.Name))
	case *build.UnaryExpr:
		out.WriteString(strconv.Quote(value.Op))
	case *build.BinaryExpr:
		out.WriteString(strconv.Quote(value.Op))
	case *build.AssignExpr:
		out.WriteString(strconv.Quote(value.Op))
	case *build.DefStmt:
		fmt.Fprintf(&out, "%q,%d,", value.Name, len(value.Params))
	case *build.LambdaExpr:
		fmt.Fprintf(&out, "%d,", len(value.Params))
	case *build.Comprehension:
		fmt.Fprintf(&out, "%v,", value.Curly)
	case *build.IfStmt:
		fmt.Fprintf(&out, "%d,%d,", len(value.True), len(value.False))
	case *build.BranchStmt:
		out.WriteString(strconv.Quote(value.Token))
	case *build.SliceExpr:
		fmt.Fprintf(&out, "%v,%v,%v,", value.From != nil, value.To != nil, value.Step != nil)
	}
	build.WalkOnce(expr, func(child *build.Expr) {
		out.WriteString(nativeClockBuildValue(*child))
		out.WriteByte(',')
	})
	out.WriteByte(')')
	return out.String()
}

func nativeClockCallName(expr build.Expr) string {
	switch value := expr.(type) {
	case *build.Ident:
		return value.Name
	case *build.DotExpr:
		receiver := value.X
		for {
			paren, ok := receiver.(*build.ParenExpr)
			if !ok {
				break
			}
			receiver = paren.X
		}
		if bag, field := nativeClockFieldValue(receiver); bag != nil {
			return nativeClockCallName(bag) + "[" + strconv.Quote(field) + "]." + value.Name
		}
		switch receiver.(type) {
		case *build.Ident, *build.DotExpr:
			return nativeClockCallName(receiver) + "." + value.Name
		}
		return fmt.Sprintf("%T.%s", receiver, value.Name)
	case *build.ParenExpr:
		return nativeClockCallName(value.X)
	}
	return nativeClockBuildValue(expr)
}

func nativeClockBuildOwner(stack []build.Expr, expr build.Expr, owners map[build.Expr]string) string {
	owner := "file"
	for _, parent := range stack {
		if value := owners[parent]; value != "" {
			owner = value
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *build.CallExpr:
			child := expr
			if i+1 < len(stack) {
				child = stack[i+1]
			}
			if !slices.Contains([]string{"use_repo", "register_toolchains", "register_execution_platforms"}, nativeClockCallName(parent.X)) {
				for arg, value := range parent.List {
					if value == child {
						if _, keyword := value.(*build.AssignExpr); !keyword {
							owner += fmt.Sprintf("/argument:%d", arg)
						}
						break
					}
				}
			}
			return owner
		case *build.IfStmt:
			child := expr
			if i+1 < len(stack) {
				child = stack[i+1]
			}
			for _, value := range parent.True {
				if value == child {
					return owner + "/then"
				}
			}
			for _, value := range parent.False {
				if value == child {
					return owner + "/else"
				}
			}
		}
	}
	return owner
}

func nativeClockSelfLabel(value, pkg string, bare bool) (string, bool) {
	if value == "" || strings.ContainsAny(value, " \t\r\n") {
		return "", false
	}
	if !bare && !strings.HasPrefix(value, "//") && !strings.HasPrefix(value, "@") && !strings.HasPrefix(value, ":") {
		return "", false
	}
	label := labels.ParseRelative(value, pkg)
	if label.Repository != "" && label.Repository != bazelGraphRepo && label.Repository != bazelGraphRepo+"+" {
		return "", false
	}
	label.Repository = ""
	return label.Format(), true
}

func (s *nativeClockScope) lexicalScope(expr build.Expr) build.Expr {
	stack := s.stacks[expr]
	for i := len(stack) - 1; i >= 0; i-- {
		if def, ok := stack[i].(*build.DefStmt); ok {
			return def
		}
	}
	return s.parsed
}

func (s *nativeClockScope) binding(scope build.Expr, name string) []build.Expr {
	if values := s.bindings[scope][name]; len(values) != 0 {
		return values
	}
	if def, ok := scope.(*build.DefStmt); ok {
		params, _ := nativeClockParams(def)
		if slices.Contains(params, name) {
			return nil
		}
	}
	return s.bindings[s.parsed][name]
}

func (s *nativeClockScope) fieldMeaning(receiver nativeClockReceiver, field string) nativeClockMeaning {
	var meaning nativeClockMeaning
	for position := range meaning.roles {
		meaning.roles[position] = s.entryRole(receiver, field, position)
	}
	return meaning
}

func (s *nativeClockScope) literalStrings(scope, expr build.Expr, seen map[build.Expr]bool) ([]*build.StringExpr, bool) {
	if expr == nil || seen[expr] {
		return nil, false
	}
	seen[expr] = true
	defer delete(seen, expr)
	switch value := expr.(type) {
	case *build.ParenExpr:
		return s.literalStrings(scope, value.X, seen)
	case *build.StringExpr:
		return []*build.StringExpr{value}, true
	case *build.Ident:
		bindings := s.binding(scope, value.Name)
		if len(bindings) == 0 {
			return nil, false
		}
		var out []*build.StringExpr
		for _, bound := range bindings {
			resolved, ok := s.literalStrings(s.lexicalScope(bound), bound, seen)
			if !ok {
				return nil, false
			}
			out = append(out, resolved...)
		}
		return out, len(out) > 0
	}
	return nil, false
}

func (s *nativeClockScope) literalString(scope, expr build.Expr) (string, bool) {
	literals, ok := s.literalStrings(scope, expr, map[build.Expr]bool{})
	if !ok || len(literals) == 0 {
		return "", false
	}
	value := literals[0].Value
	for _, literal := range literals[1:] {
		if literal.Value != value {
			return "", false
		}
	}
	return value, true
}

func (s *nativeClockScope) resolveTables(scope, expr build.Expr, seen map[build.Expr]bool) ([]nativeClockBoundExpr, bool) {
	if expr == nil || seen[expr] {
		return nil, false
	}
	seen[expr] = true
	defer delete(seen, expr)
	switch value := expr.(type) {
	case *build.ParenExpr:
		return s.resolveTables(scope, value.X, seen)
	case *build.DictExpr:
		return []nativeClockBoundExpr{{expr: value, scope: scope}}, true
	case *build.Ident:
		bindings := s.binding(scope, value.Name)
		if len(bindings) == 0 {
			return nil, false
		}
		var out []nativeClockBoundExpr
		for _, bound := range bindings {
			tables, ok := s.resolveTables(s.lexicalScope(bound), bound, seen)
			if !ok {
				return nil, false
			}
			out = append(out, tables...)
		}
		return out, len(out) > 0
	case *build.CallExpr:
		if nativeClockCallName(value.X) == "dict" {
			return []nativeClockBoundExpr{{expr: value, scope: scope}}, true
		}
	}
	if container, keyExpr, fallback, _, ok := nativeClockLookup(expr); ok {
		values, definite := s.lookupValues(scope, container, keyExpr, fallback, seen)
		if !definite || len(values) == 0 {
			return nil, false
		}
		var out []nativeClockBoundExpr
		for _, entry := range values {
			tables, ok := s.resolveTables(entry.scope, entry.expr, seen)
			if !ok {
				return nil, false
			}
			out = append(out, tables...)
		}
		return out, len(out) > 0
	}
	return nil, false
}

func (s *nativeClockScope) lookupValues(scope, container, keyExpr, fallback build.Expr, seen map[build.Expr]bool) ([]nativeClockBoundExpr, bool) {
	tables, tablesOK := s.resolveTables(scope, container, seen)
	key, keyOK := s.literalString(scope, keyExpr)
	if !tablesOK || !keyOK {
		return nil, false
	}
	var out []nativeClockBoundExpr
	for _, table := range tables {
		var matched []nativeClockBoundExpr
		opaque := false
		switch value := table.expr.(type) {
		case *build.DictExpr:
			for _, entry := range value.List {
				k, ok := s.literalString(table.scope, entry.Key)
				if !ok {
					opaque = true
					continue
				}
				if k == key {
					matched = append(matched, nativeClockBoundExpr{expr: entry.Value, scope: table.scope})
				}
			}
		case *build.CallExpr:
			for _, arg := range value.List {
				if kw, ok := arg.(*build.AssignExpr); ok {
					if ident, ok := kw.LHS.(*build.Ident); ok {
						if ident.Name == key {
							matched = append(matched, nativeClockBoundExpr{expr: kw.RHS, scope: table.scope})
						}
						continue
					}
				}
				opaque = true
			}
		default:
			return nil, false
		}
		if opaque {
			return nil, false
		}
		if len(matched) > 0 {
			out = append(out, matched...)
		} else if fallback != nil {
			out = append(out, nativeClockBoundExpr{expr: fallback, scope: scope})
		}
	}
	return out, true
}

func (s *nativeClockScope) fieldAccesses(scope, expr build.Expr, seen map[build.Expr]bool) []nativeClockFieldAccess {
	if expr == nil || seen[expr] {
		return nil
	}
	seen[expr] = true
	defer delete(seen, expr)
	switch value := expr.(type) {
	case *build.ParenExpr:
		return s.fieldAccesses(scope, value.X, seen)
	case *build.BinaryExpr:
		if value.Op == "or" || value.Op == "+" {
			var accesses []nativeClockFieldAccess
			accesses = append(accesses, s.fieldAccesses(scope, value.X, seen)...)
			accesses = append(accesses, s.fieldAccesses(scope, value.Y, seen)...)
			return accesses
		}
	case *build.Ident:
		var accesses []nativeClockFieldAccess
		for _, binding := range s.binding(scope, value.Name) {
			accesses = append(accesses, s.fieldAccesses(s.lexicalScope(binding), binding, seen)...)
		}
		return accesses
	}
	if receiver, field := nativeClockFieldValue(expr); receiver != nil {
		return []nativeClockFieldAccess{{receiver: receiver, field: field}}
	}
	return nil
}

func (s *nativeClockScope) consumers(root build.Expr, defaults bool, emit func(nativeClockProjection)) {
	build.Walk(root, func(expr build.Expr, _ []build.Expr) {
		stack := s.stacks[expr]
		owner := nativeClockBuildOwner(stack, expr, s.owners)
		scope := s.lexicalScope(expr)
		value := func(expr build.Expr, owner string, meaning nativeClockMeaning, structural bool) {
			emit(nativeClockProjection{expr: expr, scope: scope, owner: owner, meaning: meaning, structural: structural})
		}
		switch expr := expr.(type) {
		case *build.LoadStmt:
			value(expr.Module, s.owners[expr], nativeClockMeaning{roles: [3]nativeClockRole{nativeClockLabelRole}}, false)
		case *build.AssignExpr:
			if receiver, field := nativeClockFieldValue(expr.LHS); receiver != nil {
				bag := s.exprReceiver(scope, receiver)
				meaning := s.fieldMeaning(bag, field)
				if path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(bag) {
					meaning.roles[nativeClockElement] |= nativeClockFieldRole(field)
				}
				value(expr.RHS, owner+nativeClockFieldBinding(receiver, field), meaning, true)
				return
			}
			if expr.Op == "+=" || expr.Op == "|=" {
				if accesses := s.fieldAccesses(scope, expr.LHS, map[build.Expr]bool{}); len(accesses) != 0 {
					for _, access := range accesses {
						bag := s.exprReceiver(s.lexicalScope(access.receiver), access.receiver)
						meaning := s.fieldMeaning(bag, access.field)
						if path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(bag) {
							meaning.roles[nativeClockElement] |= nativeClockFieldRole(access.field)
						}
						value(expr.RHS, owner+nativeClockFieldBinding(access.receiver, access.field), meaning, true)
					}
					return
				}
			}
			name, ok := expr.LHS.(*build.Ident)
			if !ok || len(stack) == 0 {
				return
			}
			switch parent := stack[len(stack)-1].(type) {
			case *build.CallExpr:
				return
			case *build.DefStmt:
				if slices.Contains(parent.Params, build.Expr(expr)) {
					if defaults {
						var meaning nativeClockMeaning
						for position := range meaning.roles {
							meaning.roles[position] = s.paramRole(parent, name.Name, position)
						}
						if path.Base(s.file) != "MODULE.bazel" {
							meaning.roles[nativeClockElement] |= nativeClockFieldRole(name.Name)
						}
						value(expr.RHS, s.owners[expr], meaning, true)
					}
					return
				}
			}
			if path.Base(s.file) != "MODULE.bazel" && nativeClockFieldRole(name.Name) != 0 {
				value(expr.RHS, owner+"/attribute:"+name.Name, nativeClockMeaning{roles: [3]nativeClockRole{nativeClockFieldRole(name.Name)}}, true)
			}
		case *build.CallExpr:
			kind := nativeClockCallName(expr.X)
			if kind == "dict" || kind == "select" {
				return
			}
			if dot, ok := expr.X.(*build.DotExpr); ok {
				if receiver, field := nativeClockFieldValue(expr); receiver != nil {
					bag := s.exprReceiver(scope, receiver)
					if !bag.bag && len(bag.bags) == 0 && len(bag.fields) == 0 {
						if _, definite := s.lookupValues(scope, receiver, expr.List[0], nil, map[build.Expr]bool{}); definite {
							return
						}
					}
					if dot.Name != "get" && path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(bag) {
						value(expr, owner+nativeClockFieldBinding(receiver, field), nativeClockMeaning{roles: [3]nativeClockRole{nativeClockFieldRole(field)}}, true)
					}
					if len(expr.List) == 2 {
						meaning := s.fieldMeaning(bag, field)
						for position := range meaning.roles {
							meaning.roles[position] &= nativeClockLabelRole | nativeClockDirectiveRole
						}
						value(expr.List[1], s.owners[expr]+nativeClockFieldBinding(receiver, field), meaning, false)
					}
					return
				}
				if slices.Contains([]string{"append", "clear", "extend", "insert", "pop", "remove"}, dot.Name) {
					if accesses := s.fieldAccesses(scope, dot.X, map[build.Expr]bool{}); len(accesses) != 0 {
						index := 0
						if dot.Name == "insert" {
							index = 1
						}
						for _, access := range accesses {
							bag := s.exprReceiver(s.lexicalScope(access.receiver), access.receiver)
							if path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(bag) {
								value(expr, owner+nativeClockFieldBinding(access.receiver, access.field), nativeClockMeaning{roles: [3]nativeClockRole{nativeClockFieldRole(access.field)}}, true)
							}
							if slices.Contains([]string{"append", "extend", "insert"}, dot.Name) && len(expr.List) > index {
								value(expr.List[index], s.owners[expr]+nativeClockFieldBinding(access.receiver, access.field), s.fieldMeaning(bag, access.field), false)
							}
						}
						return
					}
				}
				if (dot.Name == "clear" || dot.Name == "popitem") && len(expr.List) == 0 && s.exprReceiver(scope, dot.X).bag {
					if path.Base(s.file) != "MODULE.bazel" {
						for _, field := range nativeClockFields {
							value(expr, owner+nativeClockFieldBinding(dot.X, field), nativeClockMeaning{roles: [3]nativeClockRole{nativeClockFieldRole(field)}}, true)
						}
					}
					return
				}
			}
			receiver := s.keywordReceiver(scope, expr)
			for _, arg := range expr.List {
				if keyword, ok := arg.(*build.AssignExpr); ok {
					if name, ok := keyword.LHS.(*build.Ident); ok {
						meaning := s.fieldMeaning(receiver, name.Name)
						if path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(receiver) {
							meaning.roles[nativeClockElement] |= nativeClockFieldRole(name.Name)
						}
						value(keyword.RHS, s.owners[keyword], meaning, true)
					}
					continue
				}
				if unary, ok := arg.(*build.UnaryExpr); ok && unary.Op == "**" {
					value(unary.X, s.owners[expr]+"/attributes", nativeClockMeaning{bag: &receiver}, false)
					continue
				}
				index := nativeClockPositionalIndex(expr, arg)
				if dot, ok := expr.X.(*build.DotExpr); ok && dot.Name == "update" && index == 0 {
					value(arg, s.owners[expr]+"/attributes", nativeClockMeaning{bag: &receiver}, false)
					continue
				}
				var meaning nativeClockMeaning
				for position := range meaning.roles {
					meaning.roles[position] = s.positionalRole(kind, index, position)
				}
				value(arg, fmt.Sprintf("%s/argument:%d", s.owners[expr], index), meaning, true)
			}
		}
	})
}

func (s *nativeClockScope) projectLookup(value nativeClockProjection, container, keyExpr, fallback build.Expr, seen map[build.Expr]bool, emit func(nativeClockProjection)) {
	if resolved, definite := s.lookupValues(value.scope, container, keyExpr, fallback, map[build.Expr]bool{}); definite {
		for _, entry := range resolved {
			next := value
			next.expr, next.scope = entry.expr, entry.scope
			if next.at == nil {
				next.at = value.expr
			}
			s.project(next, seen, emit)
		}
		return
	}
	next := value
	next.expr = container
	next.meaning = nativeClockMeaning{roles: [3]nativeClockRole{0, 0, value.meaning.roles[nativeClockElement]}}
	next.dictMode = nativeClockDictLookup
	if next.at == nil {
		next.at = value.expr
	}
	s.project(next, seen, emit)
	if fallback != nil {
		fb := value
		fb.expr, fb.dictMode = fallback, nativeClockDictNormal
		s.project(fb, seen, emit)
	}
}

func (s *nativeClockScope) projectSelectEntry(value nativeClockProjection, expr *build.KeyValueExpr, seen map[build.Expr]bool, emit func(nativeClockProjection)) {
	next := value
	next.dictMode = nativeClockDictNormal
	owner := value.owner + "/select:" + nativeClockBuildValue(expr.Key)
	if literals, ok := s.literalStrings(value.scope, expr.Key, map[build.Expr]bool{}); ok && !slices.ContainsFunc(literals, func(lit *build.StringExpr) bool {
		return lit.Value != "//conditions:default"
	}) {
		owner = value.owner + `/select:"//conditions:default"`
		if s.selectDefaults != nil {
			for _, lit := range literals {
				s.selectDefaults[lit] = true
			}
		}
	} else {
		keyProj := next
		keyProj.expr, keyProj.meaning, keyProj.owner = expr.Key, nativeClockMeaning{roles: [3]nativeClockRole{nativeClockLabelRole}}, owner
		s.project(keyProj, seen, emit)
	}
	valProj := next
	valProj.expr, valProj.owner = expr.Value, owner
	s.project(valProj, seen, emit)
}

func (s *nativeClockScope) project(value nativeClockProjection, seen map[build.Expr]bool, emit func(nativeClockProjection)) {
	if value.expr == nil || seen[value.expr] {
		return
	}
	seen[value.expr] = true
	defer delete(seen, value.expr)
	emit(value)
	structural := value.structural
	value.structural = false
	child := func(expr build.Expr, meaning nativeClockMeaning, owner string) {
		next := value
		next.expr, next.meaning, next.owner = expr, meaning, owner
		s.project(next, seen, emit)
	}
	element := func(role nativeClockRole) nativeClockMeaning {
		return nativeClockMeaning{roles: [3]nativeClockRole{role}}
	}
	if container, keyExpr, fallback, _, ok := nativeClockLookup(value.expr); ok {
		s.projectLookup(value, container, keyExpr, fallback, seen, emit)
		return
	}
	switch expr := value.expr.(type) {
	case *build.Ident:
		for _, binding := range s.binding(value.scope, expr.Name) {
			next := value
			next.expr, next.scope, next.structural = binding, s.lexicalScope(binding), structural
			if next.at == nil {
				next.at = expr
			}
			s.project(next, seen, emit)
		}
	case *build.ParenExpr:
		child(expr.X, value.meaning, value.owner)
	case *build.BinaryExpr:
		if slices.Contains([]string{"+", "|", "or", "and", "%"}, expr.Op) {
			child(expr.X, value.meaning, value.owner)
			child(expr.Y, value.meaning, value.owner)
		}
	case *build.ConditionalExpr:
		child(expr.Then, value.meaning, value.owner+"/then")
		child(expr.Else, value.meaning, value.owner+"/else")
	case *build.ListExpr:
		for _, entry := range expr.List {
			child(entry, value.meaning, value.owner)
		}
	case *build.TupleExpr:
		for _, entry := range expr.List {
			child(entry, value.meaning, value.owner)
		}
	case *build.DictExpr:
		for _, entry := range expr.List {
			child(entry, value.meaning, value.owner)
		}
	case *build.KeyValueExpr:
		switch value.dictMode {
		case nativeClockDictSelect:
			s.projectSelectEntry(value, expr, seen, emit)
			return
		case nativeClockDictLookup:
			next := value
			next.dictMode = nativeClockDictNormal
			next.expr, next.meaning = expr.Value, element(value.meaning.roles[nativeClockDictValue])
			s.project(next, seen, emit)
			return
		}
		owner := value.owner + "/key:" + nativeClockBuildValue(expr.Key)
		child(expr.Key, element(value.meaning.roles[nativeClockDictKey]), owner)
		meaning := element(value.meaning.roles[nativeClockDictValue])
		if key, ok := expr.Key.(*build.StringExpr); ok && value.meaning.bag != nil {
			meaning = s.fieldMeaning(*value.meaning.bag, key.Value)
			if path.Base(s.file) != "MODULE.bazel" && s.attributeEntries(*value.meaning.bag) {
				meaning.roles[nativeClockElement] |= nativeClockFieldRole(key.Value)
			}
		}
		next := value
		next.expr, next.owner, next.meaning, next.structural = expr.Value, owner, meaning, true
		s.project(next, seen, emit)
	case *build.Comprehension:
		loopRoles := map[string]nativeClockMeaning{}
		for _, clause := range expr.Clauses {
			if loop, ok := clause.(*build.ForClause); ok {
				build.Walk(loop.Vars, func(expr build.Expr, _ []build.Expr) {
					if name, ok := expr.(*build.Ident); ok {
						loopRoles[name.Name] = nativeClockMeaning{}
					}
				})
			}
		}
		body := value
		body.expr = expr.Body
		s.project(body, seen, func(projected nativeClockProjection) {
			if name, ok := projected.expr.(*build.Ident); ok {
				if meaning, ok := loopRoles[name.Name]; ok {
					for position := range meaning.roles {
						meaning.roles[position] |= projected.meaning.roles[position]
					}
					loopRoles[name.Name] = meaning
				}
			}
			emit(projected)
		})
		for _, clause := range expr.Clauses {
			if loop, ok := clause.(*build.ForClause); ok {
				var meaning nativeClockMeaning
				build.Walk(loop.Vars, func(expr build.Expr, _ []build.Expr) {
					if name, ok := expr.(*build.Ident); ok {
						for position, role := range loopRoles[name.Name].roles {
							meaning.roles[position] |= role
						}
					}
				})
				child(loop.X, meaning, value.owner)
			}
		}
	case *build.CallExpr:
		if dot, ok := expr.X.(*build.DotExpr); ok && len(expr.List) == 0 && (dot.Name == "keys" || dot.Name == "values") {
			var meaning nativeClockMeaning
			position := nativeClockDictKey
			if dot.Name == "values" {
				position = nativeClockDictValue
			}
			meaning.roles[position] = value.meaning.roles[nativeClockElement]
			child(dot.X, meaning, value.owner)
			return
		}
		switch nativeClockCallName(expr.X) {
		case "select":
			if len(expr.List) != 0 {
				next := value
				next.expr = expr.List[0]
				next.dictMode = nativeClockDictSelect
				s.project(next, seen, emit)
			}
		case "dict":
			for _, arg := range expr.List {
				switch arg := arg.(type) {
				case *build.AssignExpr:
					if key, ok := arg.LHS.(*build.Ident); ok {
						if value.dictMode == nativeClockDictLookup {
							next := value
							next.dictMode = nativeClockDictNormal
							next.expr, next.meaning = arg.RHS, element(value.meaning.roles[nativeClockDictValue])
							s.project(next, seen, emit)
							continue
						}
						meaning := element(value.meaning.roles[nativeClockDictValue])
						if value.meaning.bag != nil {
							meaning = s.fieldMeaning(*value.meaning.bag, key.Name)
						}
						next := value
						next.expr, next.owner, next.meaning, next.structural = arg.RHS, value.owner+"/binding:"+key.Name, meaning, true
						s.project(next, seen, emit)
					}
				case *build.UnaryExpr:
					if arg.Op == "**" {
						child(arg.X, value.meaning, value.owner)
					}
				default:
					child(arg, value.meaning, value.owner)
				}
			}
		}
	}
}

func nativeClockLabelKey(key string) bool {
	return tables.IsLabelArg[key] || slices.Contains([]string{"embed", "embedsrcs", "cdeps", "of"}, key)
}

func (s *nativeClockScope) attributeType(kind, attr string) buildpb.Attribute_Discriminator {
	if path.Base(s.file) == "MODULE.bazel" {
		if (kind == "go_deps.module_override" || kind == "go_deps.archive_override") && attr == "patches" {
			return buildpb.Attribute_LABEL_LIST
		}
		return buildpb.Attribute_STRING
	}
	switch kind {
	case "glob", "native.glob":
		return buildpb.Attribute_STRING_LIST
	}
	if typ, ok := s.symbols[kind][attr]; ok {
		return typ
	}
	if tables.IsLabelArg[attr] && !tables.LabelDenylist[kind+"."+attr] || slices.Contains([]string{"embed", "embedsrcs", "cdeps", "of"}, attr) {
		return buildpb.Attribute_LABEL_LIST
	}
	switch typ := lang.TypeOf[attr]; typ {
	case buildpb.Attribute_LABEL, buildpb.Attribute_LABEL_LIST, buildpb.Attribute_LABEL_LIST_DICT, buildpb.Attribute_LABEL_DICT_UNARY, buildpb.Attribute_LABEL_KEYED_STRING_DICT,
		buildpb.Attribute_STRING, buildpb.Attribute_STRING_LIST, buildpb.Attribute_STRING_DICT, buildpb.Attribute_STRING_LIST_DICT:
		return typ
	}
	if slices.Contains([]string{"name", "visibility", "default_visibility", "tags", "importpath", "importmap"}, attr) {
		return buildpb.Attribute_STRING
	}
	return buildpb.Attribute_UNKNOWN
}

func (s *nativeClockScope) attributeLabel(kind, attr string, position int) bool {
	switch s.attributeType(kind, attr) {
	case buildpb.Attribute_STRING, buildpb.Attribute_STRING_LIST, buildpb.Attribute_STRING_DICT, buildpb.Attribute_STRING_LIST_DICT:
		return false
	case buildpb.Attribute_LABEL_KEYED_STRING_DICT:
		return position != nativeClockDictValue
	case buildpb.Attribute_LABEL_LIST_DICT, buildpb.Attribute_LABEL_DICT_UNARY:
		return position != nativeClockDictKey
	}
	return true
}

func (s *nativeClockScope) attributeRole(kind, attr string, position int) nativeClockRole {
	var role nativeClockRole
	if s.attributeLabel(kind, attr, position) {
		role |= nativeClockLabelRole
	}
	if path.Base(s.file) != "MODULE.bazel" && position == nativeClockElement {
		role |= nativeClockFieldRole(attr)
	}
	if path.Base(s.file) == "MODULE.bazel" && attr == "directives" && (kind == "go_deps.gazelle_override" || kind == "go_deps.gazelle_default_attributes") {
		role |= nativeClockDirectiveRole
	}
	return role
}

func nativeClockFieldRole(field string) nativeClockRole {
	if index := slices.Index(nativeClockFields, field); index >= 0 {
		return nativeClockFirstFieldRole << index
	}
	return 0
}

func (s *nativeClockScope) keywordRole(kind, keyword string, position int) nativeClockRole {
	def := s.defs[kind]
	if def == nil {
		return s.attributeRole(kind, keyword, position)
	}
	params, _ := nativeClockParams(def)
	if slices.Contains(params, keyword) {
		return s.paramRole(def, keyword, position)
	}
	for _, param := range def.Params {
		if unary, ok := param.(*build.UnaryExpr); ok && unary.Op == "**" {
			if bag, ok := unary.X.(*build.Ident); ok {
				key := nativeClockKeywordKey{def: def, keyword: keyword, position: position}
				if cached, ok := s.keywordCache[key]; ok {
					return cached
				}
				if s.keywordActive[key] {
					s.cycleHits++
					return 0
				}
				hits := s.cycleHits
				s.keywordActive[key] = true
				role := s.entryRole(s.scopeBag(def, bag.Name), keyword, position)
				delete(s.keywordActive, key)
				if s.cycleHits == hits {
					s.keywordCache[key] = role
				}
				return role
			}
		}
	}
	return 0
}

func (s *nativeClockScope) entryRole(receiver nativeClockReceiver, key string, position int) nativeClockRole {
	if len(receiver.bags) == 0 && len(receiver.fields) == 0 {
		if nativeClockLabelKey(key) {
			return nativeClockLabelRole
		}
		return 0
	}
	var role nativeClockRole
	for _, kind := range receiver.bags {
		role |= s.keywordRole(kind, key, position)
	}
	for _, field := range receiver.fields {
		role |= s.keywordRole(field.kind, field.attr, nativeClockDictValue)
	}
	return role
}

func (s *nativeClockScope) attributeEntries(receiver nativeClockReceiver) bool {
	return receiver.bag || len(receiver.fields) == 0 || slices.ContainsFunc(receiver.fields, func(field nativeClockField) bool {
		return s.attributeType(field.kind, field.attr) == buildpb.Attribute_UNKNOWN
	})
}

func (s *nativeClockScope) keywordReceiver(scope build.Expr, call *build.CallExpr) nativeClockReceiver {
	if dot, ok := call.X.(*build.DotExpr); ok && dot.Name == "update" {
		return s.exprReceiver(scope, dot.X)
	}
	return nativeClockReceiver{bags: []string{nativeClockCallName(call.X)}}
}

func nativeClockMergeReceiver(dst *nativeClockReceiver, src nativeClockReceiver) {
	dst.bag = dst.bag || src.bag
	for _, kind := range src.bags {
		if !slices.Contains(dst.bags, kind) {
			dst.bags = append(dst.bags, kind)
		}
	}
	for _, field := range src.fields {
		if !slices.Contains(dst.fields, field) {
			dst.fields = append(dst.fields, field)
		}
	}
}

func (s *nativeClockScope) exprReceiver(scope, receiver build.Expr) nativeClockReceiver {
	switch value := receiver.(type) {
	case *build.ParenExpr:
		return s.exprReceiver(scope, value.X)
	case *build.BinaryExpr:
		if value.Op == "or" || value.Op == "+" {
			var result nativeClockReceiver
			nativeClockMergeReceiver(&result, s.exprReceiver(scope, value.X))
			nativeClockMergeReceiver(&result, s.exprReceiver(scope, value.Y))
			return result
		}
	case *build.Ident:
		return s.scopeBag(scope, value.Name)
	}
	if parent, field := nativeClockFieldValue(receiver); parent != nil {
		var result nativeClockReceiver
		for _, kind := range s.exprReceiver(scope, parent).bags {
			f := nativeClockField{kind, field}
			if !slices.Contains(result.fields, f) {
				result.fields = append(result.fields, f)
			}
		}
		return result
	}
	return nativeClockReceiver{}
}

func (s *nativeClockScope) scopeBag(scope build.Expr, name string) nativeClockReceiver {
	key := nativeClockReceiverKey{scope: scope, name: name}
	if cached, ok := s.bagCache[key]; ok {
		return cached
	}
	if s.bagActive[key] {
		s.cycleHits++
		return nativeClockReceiver{}
	}
	hits := s.cycleHits
	s.bagActive[key] = true
	defer delete(s.bagActive, key)
	var result nativeClockReceiver
	if def, ok := scope.(*build.DefStmt); ok {
		for _, param := range def.Params {
			if unary, ok := param.(*build.UnaryExpr); ok && unary.Op == "**" && nativeClockNames(unary.X, name) {
				result.bag = true
			}
		}
	}
	build.Walk(scope, func(expr build.Expr, stack []build.Expr) {
		call, ok := expr.(*build.CallExpr)
		if !ok {
			return
		}
		kind := nativeClockCallName(call.X)
		for _, arg := range call.List {
			switch arg := arg.(type) {
			case *build.UnaryExpr:
				if arg.Op == "**" && nativeClockNames(arg.X, name) {
					result.bag = true
					var copied nativeClockReceiver
					if binding, ok := stack[len(stack)-1].(*build.AssignExpr); ok && kind == "dict" && binding.RHS == call {
						if target, ok := binding.LHS.(*build.Ident); ok {
							copied = s.scopeBag(scope, target.Name)
						}
					}
					if len(copied.bags) == 0 && len(copied.fields) == 0 {
						copied.bags = []string{kind}
					}
					nativeClockMergeReceiver(&result, copied)
				}
			case *build.AssignExpr:
				if attr, ok := arg.LHS.(*build.Ident); ok && nativeClockNames(arg.RHS, name) {
					f := nativeClockField{kind, attr.Name}
					if !slices.Contains(result.fields, f) {
						result.fields = append(result.fields, f)
					}
				}
			}
		}
	})
	for _, bound := range s.binding(scope, name) {
		nativeClockMergeReceiver(&result, s.exprReceiver(s.lexicalScope(bound), bound))
	}
	if s.cycleHits == hits {
		s.bagCache[key] = result
	}
	return result
}

func nativeClockNames(expr build.Expr, name string) bool {
	ident, ok := expr.(*build.Ident)
	return ok && ident.Name == name
}

func (s *nativeClockScope) positionalRole(kind string, index, position int) nativeClockRole {
	switch {
	case index < 0:
		return 0
	case kind == "Label":
		return nativeClockLabelRole
	case kind == "exports_files" || kind == "native.exports_files":
		if index == 0 {
			return nativeClockLabelRole
		}
		return 0
	}
	if def := s.defs[kind]; def != nil {
		if params, positional := nativeClockParams(def); index < positional {
			return s.paramRole(def, params[index], position)
		}
	}
	return 0
}

func (s *nativeClockScope) defSummary(def *build.DefStmt) map[string][3]nativeClockRole {
	if cached, ok := s.paramCache[def]; ok {
		return cached
	}
	if s.paramActive[def] {
		s.cycleHits++
		return nil
	}
	hits := s.cycleHits
	savedDefaults := s.selectDefaults
	s.selectDefaults = nil
	s.paramActive[def] = true
	defer func() {
		delete(s.paramActive, def)
		s.selectDefaults = savedDefaults
	}()
	summary := map[string][3]nativeClockRole{}
	s.consumers(def, false, func(root nativeClockProjection) {
		s.project(root, map[build.Expr]bool{}, func(projected nativeClockProjection) {
			if ident, ok := projected.expr.(*build.Ident); ok && projected.scope == def {
				roles := summary[ident.Name]
				for position := range roles {
					roles[position] |= projected.meaning.roles[position]
				}
				summary[ident.Name] = roles
			}
		})
	})
	if s.cycleHits == hits {
		s.paramCache[def] = summary
	}
	return summary
}

func (s *nativeClockScope) paramRole(def *build.DefStmt, param string, position int) nativeClockRole {
	return s.defSummary(def)[param][position]
}
func nativeClockParams(def *build.DefStmt) ([]string, int) {
	var names []string
	positional := -1
	for _, param := range def.Params {
		switch param := param.(type) {
		case *build.Ident:
			names = append(names, param.Name)
		case *build.AssignExpr:
			if ident, ok := param.LHS.(*build.Ident); ok {
				names = append(names, ident.Name)
			}
		case *build.UnaryExpr:
			if positional < 0 {
				positional = len(names)
			}
		}
	}
	if positional < 0 {
		positional = len(names)
	}
	return names, positional
}

func nativeClockPositionalIndex(call *build.CallExpr, child build.Expr) int {
	index := 0
	for _, arg := range call.List {
		if unary, ok := arg.(*build.UnaryExpr); ok && (unary.Op == "*" || unary.Op == "**") {
			return -1
		}
		if _, keyword := arg.(*build.AssignExpr); keyword {
			continue
		}
		if arg == child {
			return index
		}
		index++
	}
	return -1
}

func nativeClockSelectDefault(stack []build.Expr, key *build.StringExpr) bool {
	if key.Value != "//conditions:default" || len(stack) < 3 {
		return false
	}
	entry, ok := stack[len(stack)-1].(*build.KeyValueExpr)
	call, isCall := stack[len(stack)-3].(*build.CallExpr)
	return ok && entry.Key == key && isCall && nativeClockCallName(call.X) == "select"
}

func nativeClockLookup(expr build.Expr) (container, key, fallback build.Expr, method string, ok bool) {
	switch value := expr.(type) {
	case *build.ParenExpr:
		return nativeClockLookup(value.X)
	case *build.IndexExpr:
		return value.X, value.Y, nil, "", true
	case *build.CallExpr:
		if dot, ok := value.X.(*build.DotExpr); ok && (dot.Name == "get" || dot.Name == "setdefault" || dot.Name == "pop") && (len(value.List) == 1 || len(value.List) == 2) {
			var fb build.Expr
			if len(value.List) == 2 {
				fb = value.List[1]
			}
			return dot.X, value.List[0], fb, dot.Name, true
		}
	}
	return nil, nil, nil, "", false
}

func nativeClockFieldValue(expr build.Expr) (build.Expr, string) {
	container, key, _, _, ok := nativeClockLookup(expr)
	if !ok {
		return nil, ""
	}
	if literal, ok := key.(*build.StringExpr); ok {
		return container, literal.Value
	}
	return nil, ""
}

func nativeClockFieldBinding(receiver build.Expr, field string) string {
	return "/binding:" + nativeClockBuildValue(receiver) + "/field:" + field
}

func nativeClockDirectiveLabels(comment string) []nativeClockDirectiveLabel {
	match := nativeClockDirective.FindStringSubmatch(comment)
	if match == nil {
		return nil
	}
	kind, value := match[1], match[2]
	fields := strings.Fields(value)
	switch kind {
	case "resolve", "resolve_regexp":
		if len(fields) != 3 && len(fields) != 4 {
			return nil
		}
		if kind == "resolve_regexp" {
			if _, err := regexp.Compile(fields[len(fields)-2]); err != nil {
				return nil
			}
		}
		return []nativeClockDirectiveLabel{{kind + ":" + strings.Join(fields[:len(fields)-1], " "), fields[len(fields)-1]}}
	case "map_kind":
		if len(fields) != 3 {
			return nil
		}
		return []nativeClockDirectiveLabel{{kind + ":" + fields[0] + " " + fields[1], fields[2]}}
	case "go_visibility":
		return []nativeClockDirectiveLabel{{kind, value}}
	case "go_proto_compilers", "go_grpc_compilers":
		if value == "" {
			return nil
		}
		var labels []nativeClockDirectiveLabel
		for _, part := range strings.Split(value, ",") {
			labels = append(labels, nativeClockDirectiveLabel{kind, strings.TrimSpace(part)})
		}
		return labels
	}
	return nil
}

func nativeClockBuildItems(file string, data []byte) ([]nativeClockProtectedItem, error) {
	parsed, err := build.Parse(file, data)
	if err != nil {
		return nil, err
	}
	pkg := path.Dir(file)
	if pkg == "." {
		pkg = ""
	}
	scope := &nativeClockScope{
		file:           file,
		parsed:         parsed,
		symbols:        map[string]map[string]buildpb.Attribute_Discriminator{},
		defs:           map[string]*build.DefStmt{},
		bindings:       map[build.Expr]map[string][]build.Expr{},
		stacks:         map[build.Expr][]build.Expr{},
		owners:         map[build.Expr]string{},
		paramCache:     map[*build.DefStmt]map[string][3]nativeClockRole{},
		paramActive:    map[*build.DefStmt]bool{},
		bagCache:       map[nativeClockReceiverKey]nativeClockReceiver{},
		bagActive:      map[nativeClockReceiverKey]bool{},
		keywordCache:   map[nativeClockKeywordKey]nativeClockRole{},
		keywordActive:  map[nativeClockKeywordKey]bool{},
		selectDefaults: map[*build.StringExpr]bool{},
	}
	for _, stmt := range parsed.Stmt {
		switch stmt := stmt.(type) {
		case *build.LoadStmt:
			origin := stmt.Module.Value
			if label, ok := nativeClockSelfLabel(origin, pkg, true); ok {
				origin = label
			}
			if rules, ok := nativeClockLoadedRules[origin]; ok {
				for i, to := range stmt.To {
					if attributes, ok := rules[stmt.From[i].Name]; ok {
						scope.symbols[to.Name] = attributes
					}
				}
			}
		case *build.DefStmt:
			scope.defs[stmt.Name] = stmt
		}
	}
	var items []nativeClockProtectedItem
	occurrences := map[string]int{}
	record := func(expr build.Expr, owner, kind, value string) {
		start, _ := expr.Span()
		items = append(items, nativeClockProtectedItem{owner, kind, value, start.Line})
	}
	build.Walk(parsed, func(expr build.Expr, stack []build.Expr) {
		scope.stacks[expr] = slices.Clone(stack)
		owner := nativeClockBuildOwner(stack, expr, scope.owners)
		groups := []*build.Comments{expr.Comment()}
		switch value := expr.(type) {
		case *build.CallExpr:
			groups = append(groups, &value.End.Comments)
		case *build.ListExpr:
			groups = append(groups, &value.End.Comments)
		case *build.DictExpr:
			groups = append(groups, &value.End.Comments)
		case *build.TupleExpr:
			groups = append(groups, &value.End.Comments)
		case *build.ParenExpr:
			groups = append(groups, &value.End.Comments)
		case *build.SetExpr:
			groups = append(groups, &value.End.Comments)
		case *build.Comprehension:
			groups = append(groups, &value.End.Comments)
		case *build.LoadStmt:
			groups = append(groups, &value.Rparen.Comments)
		}
		for _, group := range groups {
			for _, comments := range [][]build.Comment{group.Before, group.Suffix, group.After} {
				for _, comment := range comments {
					for _, value := range nativeClockFoldedReferences(comment.Token) {
						items = append(items, nativeClockProtectedItem{"file/comment", "folded module path", value, comment.Start.Line})
					}
					for _, value := range strings.FieldsFunc(comment.Token, func(c rune) bool {
						return c == ' ' || c == '\t' || strings.ContainsRune("`'\"()[]{},", c)
					}) {
						if label, ok := nativeClockSelfLabel(value, pkg, false); ok {
							items = append(items, nativeClockProtectedItem{"file/comment", "carried label", label, comment.Start.Line})
						}
					}
				}
			}
		}
		switch value := expr.(type) {
		case *build.DefStmt:
			scope.owners[expr] = owner + "/def:" + value.Name
		case *build.CallExpr:
			kind := nativeClockCallName(value.X)
			key := owner + "/call:" + kind
			for _, arg := range value.List {
				if attr, ok := arg.(*build.AssignExpr); ok {
					if name, ok := attr.LHS.(*build.Ident); ok && slices.Contains([]string{"name", "path", "module_name"}, name.Name) {
						key += "/" + name.Name + ":" + nativeClockBuildValue(attr.RHS)
					}
				}
			}
			switch stack[len(stack)-1].(type) {
			case *build.File, *build.DefStmt, *build.IfStmt, *build.ForStmt:
				occurrences[key]++
				scope.owners[expr] = fmt.Sprintf("%s#%d", key, occurrences[key])
			default:
				scope.owners[expr] = key
			}
			if file == "MODULE.bazel" && len(stack) == 1 {
				if ident, ok := value.X.(*build.Ident); ok && ident.Name == "module" {
					record(expr, owner, "root module declaration", nativeClockBuildValue(value))
				}
			}
		case *build.AssignExpr:
			name := nativeClockCallName(value.LHS)
			scope.owners[expr] = owner + "/binding:" + name
			if file == "MODULE.bazel" && len(stack) == 1 {
				binds := false
				build.Walk(value.LHS, func(target build.Expr, _ []build.Expr) {
					if ident, ok := target.(*build.Ident); ok && ident.Name == "go_deps" {
						binds = true
					}
				})
				if binds {
					record(expr, owner, "go_deps binding", nativeClockBuildValue(value))
				}
			}
			if ident, ok := value.LHS.(*build.Ident); ok && len(stack) > 0 {
				isBinding := true
				switch parent := stack[len(stack)-1].(type) {
				case *build.CallExpr:
					isBinding = false
				case *build.DefStmt:
					isBinding = !slices.Contains(parent.Params, build.Expr(value))
				}
				if isBinding {
					lex := scope.lexicalScope(expr)
					if scope.bindings[lex] == nil {
						scope.bindings[lex] = map[string][]build.Expr{}
					}
					scope.bindings[lex][ident.Name] = append(scope.bindings[lex][ident.Name], value.RHS)
				}
			}
		case *build.KeyValueExpr:
			scope.owners[expr] = owner + "/key:" + nativeClockBuildValue(value.Key)
		case *build.LoadStmt:
			scope.owners[expr] = owner + "/load"
		case *build.IfStmt:
			scope.owners[expr] = owner + "/if:" + nativeClockBuildValue(value.Cond)
		case *build.ForStmt:
			scope.owners[expr] = owner + "/for:" + nativeClockBuildValue(value.Vars) + ":" + nativeClockBuildValue(value.X)
		}
	})
	projectedLabels := map[*build.StringExpr]bool{}
	scope.consumers(parsed, true, func(root nativeClockProjection) {
		scope.project(root, map[build.Expr]bool{}, func(projected nativeClockProjection) {
			at := projected.at
			if at == nil {
				at = projected.expr
			}
			if projected.structural {
				if ident, ok := projected.expr.(*build.Ident); !ok || len(scope.binding(projected.scope, ident.Name)) == 0 {
					for _, field := range nativeClockFields {
						if projected.meaning.roles[nativeClockElement]&nativeClockFieldRole(field) != 0 {
							record(projected.expr, projected.owner, field, nativeClockBuildValue(projected.expr))
						}
					}
				}
			}
			literal, ok := projected.expr.(*build.StringExpr)
			if !ok {
				return
			}
			role := projected.meaning.roles[nativeClockElement]
			if role&nativeClockLabelRole != 0 {
				if label, ok := nativeClockSelfLabel(literal.Value, pkg, true); ok {
					projectedLabels[literal] = true
					record(at, projected.owner, "carried label", label)
				}
			}
			if role&nativeClockDirectiveRole != 0 {
				for _, line := range strings.Split("# "+literal.Value, "\n") {
					for _, directive := range nativeClockDirectiveLabels(line) {
						if !strings.HasPrefix(directive.label, "@") {
							continue
						}
						if label, ok := nativeClockSelfLabel(directive.label, pkg, true); ok {
							record(literal, projected.owner+"/gazelle:"+directive.key, "Gazelle directive label", label)
						}
					}
				}
			}
		})
	})
	build.Walk(parsed, func(expr build.Expr, stack []build.Expr) {
		literal, ok := expr.(*build.StringExpr)
		if !ok {
			return
		}
		owner := nativeClockBuildOwner(stack, expr, scope.owners)
		if nativeClockHasFoldedPath(literal.Value) {
			record(expr, owner, "folded module path", literal.Value)
		}
		if !projectedLabels[literal] && !scope.selectDefaults[literal] && !nativeClockSelectDefault(stack, literal) {
			if label, ok := nativeClockSelfLabel(literal.Value, pkg, false); ok {
				record(expr, owner, "carried label", label)
			}
		}
		for _, expansion := range nativeClockLocation.FindAllStringSubmatch(literal.Value, -1) {
			if label, ok := nativeClockSelfLabel(strings.TrimSpace(expansion[1]), pkg, true); ok {
				record(expr, owner, "carried location label", label)
			}
		}
	})
	comments := func(stmts []build.Expr, owner string) {
		for _, stmt := range stmts {
			groups := stmt.Comment()
			for _, group := range [][]build.Comment{groups.Before, groups.After} {
				for _, comment := range group {
					for _, directive := range nativeClockDirectiveLabels(comment.Token) {
						if label, ok := nativeClockSelfLabel(directive.label, pkg, true); ok {
							items = append(items, nativeClockProtectedItem{owner + "/gazelle:" + directive.key, "Gazelle directive label", label, comment.Start.Line})
						}
					}
				}
			}
		}
	}
	if path.Base(file) == "BUILD" || path.Base(file) == "BUILD.bazel" || strings.HasSuffix(file, ".bzl") {
		comments(parsed.Stmt, "file")
	}
	if strings.HasSuffix(file, ".bzl") {
		build.Walk(parsed, func(expr build.Expr, _ []build.Expr) {
			if def, ok := expr.(*build.DefStmt); ok {
				comments(def.Body, scope.owners[expr])
			}
		})
	}
	slices.SortStableFunc(items, func(a, b nativeClockProtectedItem) int { return a.line - b.line })
	return items, nil
}

func nativeClockGoItems(file string, data []byte) ([]nativeClockProtectedItem, error) {
	positions := token.NewFileSet()
	parsed, err := parser.ParseFile(positions, file, data, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var items []nativeClockProtectedItem
	var stack []ast.Node
	printed := nativeClockGoValue
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		owner := "file"
		for i, parent := range stack {
			child := node
			if i+1 < len(stack) {
				child = stack[i+1]
			}
			switch parent := parent.(type) {
			case *ast.FuncDecl:
				owner += "/func:" + parent.Name.Name
				if parent.Recv != nil {
					owner += ":" + printed(parent.Recv)
				}
			case *ast.TypeSpec:
				owner += "/type:" + parent.Name.Name
			case *ast.ValueSpec:
				for _, name := range parent.Names {
					owner += "/value:" + name.Name
				}
				for index, value := range parent.Values {
					if value == child {
						owner += fmt.Sprintf("/slot:%d", index)
					}
				}
			case *ast.ImportSpec:
				owner += "/import"
				if parent.Name != nil {
					owner += ":" + parent.Name.Name
				}
			case *ast.CallExpr:
				owner += "/call:" + printed(parent.Fun)
				for index, arg := range parent.Args {
					if arg == child {
						owner += fmt.Sprintf("/argument:%d", index)
					}
				}
			case *ast.KeyValueExpr:
				owner += "/key:" + printed(parent.Key)
			case *ast.AssignStmt:
				for _, lhs := range parent.Lhs {
					owner += "/assign:" + printed(lhs)
				}
				for index, value := range parent.Rhs {
					if value == child {
						owner += fmt.Sprintf("/slot:%d", index)
					}
				}
			case *ast.Field:
				for _, name := range parent.Names {
					owner += "/field:" + name.Name
				}
			}
		}
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			value, err := strconv.Unquote(literal.Value)
			if err == nil && nativeClockHasFoldedPath(value) {
				items = append(items, nativeClockProtectedItem{owner, "folded module path", value, positions.Position(literal.Pos()).Line})
			}
		}
		stack = append(stack, node)
		return true
	})
	for _, group := range parsed.Comments {
		for _, comment := range group.List {
			for _, value := range nativeClockFoldedReferences(comment.Text) {
				items = append(items, nativeClockProtectedItem{"file/comment", "folded module path", value, positions.Position(comment.Pos()).Line})
			}
		}
	}
	slices.SortStableFunc(items, func(a, b nativeClockProtectedItem) int { return a.line - b.line })
	return items, nil
}

func nativeClockGoValue(root ast.Node) string {
	var out strings.Builder
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil {
			out.WriteByte(')')
			return false
		}
		fmt.Fprintf(&out, "%T(", node)
		switch value := node.(type) {
		case *ast.Ident:
			out.WriteString(strconv.Quote(value.Name))
		case *ast.BasicLit:
			text := value.Value
			if value.Kind == token.STRING {
				text, _ = strconv.Unquote(text)
			}
			fmt.Fprintf(&out, "%s:%q", value.Kind, text)
		case *ast.BinaryExpr:
			out.WriteString(value.Op.String())
		case *ast.UnaryExpr:
			out.WriteString(value.Op.String())
		case *ast.AssignStmt:
			out.WriteString(value.Tok.String())
		case *ast.ChanType:
			fmt.Fprintf(&out, "%d", value.Dir)
		case *ast.CallExpr:
			fmt.Fprintf(&out, "%v", value.Ellipsis.IsValid())
		}
		return true
	})
	return out.String()
}

func nativeClockFoldedReferences(text string) []string {
	var references []string
	for _, field := range strings.FieldsFunc(text, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./-", c))
	}) {
		field = strings.TrimRight(field, ".")
		if nativeClockHasFoldedPath(field) {
			references = append(references, field)
		}
	}
	return references
}
