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
	"before":    buildpb.Attribute_STRING,
	"bun_args":  buildpb.Attribute_STRING_LIST,
	"command":   buildpb.Attribute_STRING_LIST,
	"data":      buildpb.Attribute_LABEL_LIST,
	"directory": buildpb.Attribute_STRING,
	"env":       buildpb.Attribute_STRING_DICT,
	"script":    buildpb.Attribute_STRING,
	"srcs":      buildpb.Attribute_LABEL_LIST,
	"tags":      buildpb.Attribute_STRING_LIST,
}

var nativeClockGoRules = map[string]map[string]buildpb.Attribute_Discriminator{
	"go_library":   nativeClockGoAttributes,
	"go_binary":    nativeClockGoAttributes,
	"go_test":      nativeClockGoAttributes,
	"go_test_part": nativeClockGoAttributes,
}

var nativeClockLoadedRules = map[string]map[string]map[string]buildpb.Attribute_Discriminator{
	"@rules_go//go:def.bzl": nativeClockGoRules,
	"//bazel/go:defs.bzl":   nativeClockGoRules,
	"//bazel/bun:defs.bzl":  {"bun_test": nativeClockBunAttributes, "bun_script_test": nativeClockBunAttributes},
}

type nativeClockRole uint8

const (
	nativeClockLabelRole nativeClockRole = 1 << iota
	nativeClockDirectiveRole
	nativeClockFirstFieldRole
)

type nativeClockScope struct {
	file    string
	parsed  *build.File
	symbols map[string]map[string]buildpb.Attribute_Discriminator
	defs    map[string]*build.DefStmt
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
		return nativeClockCallName(value.X) + "." + value.Name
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

func (s nativeClockScope) role(stack []build.Expr, expr build.Expr, position int, visited map[string]bool) nativeClockRole {
	child := expr
	for i := len(stack) - 1; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *build.LoadStmt:
			if parent.Module == child {
				return nativeClockLabelRole
			}
			return 0
		case *build.IndexExpr:
			if parent.Y == child {
				if i > 0 {
					if assign, ok := stack[i-1].(*build.AssignExpr); ok && assign.LHS == parent {
						return s.entryKeyRole(s.receiver(stack[:i], parent.X), visited)
					}
				}
				return 0
			}
		case *build.KeyValueExpr:
			key := parent.Key == child
			if nativeClockSelectDict(stack[:i]) {
				if key {
					return nativeClockLabelRole
				}
				break
			}
			position = nativeClockDictValue
			if key {
				position = nativeClockDictKey
			}
			if fields, ok := s.dictFields(stack[:i]); ok {
				var role nativeClockRole
				for _, field := range fields {
					role |= s.keywordRole(field.kind, field.attr, position, visited)
				}
				return role
			}
			if name, ok := parent.Key.(*build.StringExpr); ok && !key && nativeClockLabelKey(name.Value) {
				return nativeClockLabelRole
			}
		case *build.ForClause:
			if child != parent.X || position == nativeClockDictValue {
				return 0
			}
			comprehension := stack[i-1].(*build.Comprehension)
			carries := func(body build.Expr) bool {
				found := false
				build.Walk(parent.Vars, func(loop build.Expr, _ []build.Expr) {
					if ident, ok := loop.(*build.Ident); ok && nativeClockCarries(body, ident.Name) {
						found = true
					}
				})
				return found
			}
			position = nativeClockElement
			if entry, ok := comprehension.Body.(*build.KeyValueExpr); ok {
				switch {
				case carries(entry.Key):
					position = nativeClockDictKey
				case carries(entry.Value):
					position = nativeClockDictValue
				default:
					return 0
				}
			} else if !carries(comprehension.Body) {
				return 0
			}
			child = comprehension
			i--
			continue
		case *build.IfClause:
			return 0
		case *build.AssignExpr:
			if index, ok := parent.LHS.(*build.IndexExpr); ok {
				if key, ok := index.Y.(*build.StringExpr); ok && child == parent.RHS {
					return s.entryRole(s.receiver(stack[:i], index.X), key.Value, position, visited)
				}
				break
			}
			attr, ok := parent.LHS.(*build.Ident)
			if !ok {
				break
			}
			if i > 0 {
				switch outer := stack[i-1].(type) {
				case *build.CallExpr:
					return s.keywordRole(nativeClockCallName(outer.X), attr.Name, position, visited)
				case *build.DefStmt:
					if slices.Contains(outer.Params, build.Expr(parent)) {
						return s.paramRole(outer, attr.Name, position, visited)
					}
				}
			}
			return s.bindingRole(stack[:i], attr.Name, position, visited)
		case *build.CallExpr:
			if dot, ok := parent.X.(*build.DotExpr); ok {
				if child == parent.X {
					if len(parent.List) == 0 && (dot.Name == "keys" && position == nativeClockDictKey || dot.Name == "values" && position == nativeClockDictValue) {
						position = nativeClockElement
						child = parent
						continue
					}
					return 0
				}
				if dot.Name == "setdefault" && len(parent.List) == 2 && parent.List[1] == child {
					if key, ok := parent.List[0].(*build.StringExpr); ok {
						return s.entryRole(s.receiver(stack[:i], dot.X), key.Value, position, visited)
					}
					return 0
				}
				index := nativeClockPositionalIndex(parent, child)
				if (dot.Name == "append" || dot.Name == "extend") && index == 0 || dot.Name == "insert" && index == 1 {
					if receiver, key := nativeClockFieldValue(dot.X); receiver != nil {
						return s.entryRole(s.receiver(stack[:i], receiver), key, position, visited)
					}
				}
			}
			kind := nativeClockCallName(parent.X)
			if kind == "select" {
				break
			}
			return s.positionalRole(kind, nativeClockPositionalIndex(parent, child), position, visited)
		}
		child = stack[i]
	}
	return 0
}

func (s nativeClockScope) bindingRole(stack []build.Expr, name string, position int, visited map[string]bool) nativeClockRole {
	var local *build.DefStmt
	owner := "file"
	for i := len(stack) - 1; i >= 0; i-- {
		if def, ok := stack[i].(*build.DefStmt); ok {
			local, owner = def, "def:"+def.Name
			break
		}
	}
	key := fmt.Sprintf("%s/binding:%s/%d", owner, name, position)
	if visited[key] {
		return 0
	}
	visited[key] = true
	var role nativeClockRole
	build.Walk(s.parsed, func(expr build.Expr, uses []build.Expr) {
		ident, ok := expr.(*build.Ident)
		if !ok || ident.Name != name || local != nil && !slices.Contains(uses, build.Expr(local)) {
			return
		}
		if assign, ok := uses[len(uses)-1].(*build.AssignExpr); ok && assign.LHS == expr {
			return
		}
		role |= s.role(uses, ident, position, visited)
	})
	return role
}

func nativeClockLabelKey(key string) bool {
	return tables.IsLabelArg[key] || slices.Contains([]string{"embed", "embedsrcs", "cdeps", "of"}, key)
}

func (s nativeClockScope) attributeType(kind, attr string) buildpb.Attribute_Discriminator {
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

func (s nativeClockScope) attributeLabel(kind, attr string, position int) bool {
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

func (s nativeClockScope) attributeRole(kind, attr string, position int) nativeClockRole {
	var role nativeClockRole
	if s.attributeLabel(kind, attr, position) {
		role |= nativeClockLabelRole
	}
	if position == nativeClockElement {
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

func (s nativeClockScope) keywordRole(kind, keyword string, position int, visited map[string]bool) nativeClockRole {
	def := s.defs[kind]
	if def == nil {
		return s.attributeRole(kind, keyword, position)
	}
	params, _ := nativeClockParams(def)
	if slices.Contains(params, keyword) {
		return s.paramRole(def, keyword, position, visited)
	}
	for _, param := range def.Params {
		if unary, ok := param.(*build.UnaryExpr); ok && unary.Op == "**" {
			if bag, ok := unary.X.(*build.Ident); ok {
				key := fmt.Sprintf("%s.**%s/%d", def.Name, keyword, position)
				if visited[key] {
					return 0
				}
				visited[key] = true
				return s.entryRole(s.scopeReceiver(def, bag.Name, map[string]bool{}), keyword, position, visited)
			}
		}
	}
	return 0
}

func (s nativeClockScope) entryRole(receiver nativeClockReceiver, key string, position int, visited map[string]bool) nativeClockRole {
	if len(receiver.bags) == 0 && len(receiver.fields) == 0 {
		if nativeClockLabelKey(key) {
			return nativeClockLabelRole
		}
		return 0
	}
	var role nativeClockRole
	for _, kind := range receiver.bags {
		role |= s.keywordRole(kind, key, position, visited)
	}
	for _, field := range receiver.fields {
		role |= s.keywordRole(field.kind, field.attr, nativeClockDictValue, visited)
	}
	return role
}

func (s nativeClockScope) entryKeyRole(receiver nativeClockReceiver, visited map[string]bool) nativeClockRole {
	var role nativeClockRole
	for _, field := range receiver.fields {
		role |= s.keywordRole(field.kind, field.attr, nativeClockDictKey, visited)
	}
	return role
}

func (s nativeClockScope) attributeEntries(receiver nativeClockReceiver) bool {
	return receiver.bag || len(receiver.fields) == 0 || slices.ContainsFunc(receiver.fields, func(field nativeClockField) bool {
		return s.attributeType(field.kind, field.attr) == buildpb.Attribute_UNKNOWN
	})
}

func (s nativeClockScope) receiver(stack []build.Expr, receiver build.Expr) nativeClockReceiver {
	name, ok := receiver.(*build.Ident)
	if !ok || len(stack) == 0 {
		return nativeClockReceiver{}
	}
	scope := stack[0]
	for i := len(stack) - 1; i >= 0; i-- {
		if def, ok := stack[i].(*build.DefStmt); ok {
			scope = def
			break
		}
	}
	return s.scopeReceiver(scope, name.Name, map[string]bool{})
}

func (s nativeClockScope) scopeReceiver(scope build.Expr, name string, seen map[string]bool) nativeClockReceiver {
	var result nativeClockReceiver
	if seen[name] {
		return result
	}
	seen[name] = true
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
							copied = s.scopeReceiver(scope, target.Name, seen)
						}
					}
					if len(copied.bags) == 0 && len(copied.fields) == 0 {
						copied.bags = []string{kind}
					}
					result.bags = append(result.bags, copied.bags...)
					result.fields = append(result.fields, copied.fields...)
				}
			case *build.AssignExpr:
				if attr, ok := arg.LHS.(*build.Ident); ok && nativeClockNames(arg.RHS, name) {
					result.fields = append(result.fields, nativeClockField{kind, attr.Name})
				}
			}
		}
	})
	return result
}

func nativeClockNames(expr build.Expr, name string) bool {
	ident, ok := expr.(*build.Ident)
	return ok && ident.Name == name
}

func (s nativeClockScope) positionalRole(kind string, index, position int, visited map[string]bool) nativeClockRole {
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
			return s.paramRole(def, params[index], position, visited)
		}
	}
	return 0
}

func (s nativeClockScope) paramRole(def *build.DefStmt, param string, position int, visited map[string]bool) nativeClockRole {
	key := fmt.Sprintf("%s.%s/%d", def.Name, param, position)
	if visited[key] {
		return 0
	}
	visited[key] = true
	var role nativeClockRole
	for _, stmt := range def.Body {
		build.Walk(stmt, func(expr build.Expr, _ []build.Expr) {
			call, ok := expr.(*build.CallExpr)
			if !ok {
				return
			}
			kind := nativeClockCallName(call.X)
			index := 0
			for _, arg := range call.List {
				if keyword, ok := arg.(*build.AssignExpr); ok {
					if attr, ok := keyword.LHS.(*build.Ident); ok && nativeClockCarries(keyword.RHS, param) {
						role |= s.keywordRole(kind, attr.Name, position, visited)
					}
					continue
				}
				if unary, ok := arg.(*build.UnaryExpr); ok && (unary.Op == "*" || unary.Op == "**") {
					continue
				}
				if nativeClockCarries(arg, param) {
					role |= s.positionalRole(kind, index, position, visited)
				}
				index++
			}
		})
	}
	return role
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

func nativeClockCarries(expr build.Expr, param string) bool {
	carries := func(expr build.Expr) bool { return nativeClockCarries(expr, param) }
	switch value := expr.(type) {
	case *build.Ident:
		return value.Name == param
	case *build.ParenExpr:
		return carries(value.X)
	case *build.BinaryExpr:
		return (value.Op == "+" || value.Op == "|") && (carries(value.X) || carries(value.Y))
	case *build.ConditionalExpr:
		return carries(value.Then) || carries(value.Else)
	case *build.ListExpr:
		return slices.ContainsFunc(value.List, carries)
	case *build.TupleExpr:
		return slices.ContainsFunc(value.List, carries)
	case *build.Comprehension:
		return slices.ContainsFunc(value.Clauses, func(clause build.Expr) bool {
			loop, ok := clause.(*build.ForClause)
			return ok && carries(loop.X)
		})
	case *build.CallExpr:
		if dot, ok := value.X.(*build.DotExpr); ok && len(value.List) == 0 && (dot.Name == "keys" || dot.Name == "values") {
			return carries(dot.X)
		}
	}
	return false
}

func nativeClockSelectDict(stack []build.Expr) bool {
	if len(stack) < 2 {
		return false
	}
	call, ok := stack[len(stack)-2].(*build.CallExpr)
	return ok && nativeClockCallName(call.X) == "select" && len(call.List) > 0 && call.List[0] == stack[len(stack)-1]
}

func (s nativeClockScope) dictFields(stack []build.Expr) ([]nativeClockField, bool) {
	if len(stack) == 0 {
		return nil, false
	}
	child := stack[len(stack)-1]
	for i := len(stack) - 2; i >= 1; i-- {
		switch parent := stack[i].(type) {
		case *build.BinaryExpr, *build.ParenExpr:
			child = parent
			continue
		case *build.AssignExpr:
			if parent.RHS != child {
				return nil, false
			}
			switch lhs := parent.LHS.(type) {
			case *build.Ident:
				if call, ok := stack[i-1].(*build.CallExpr); ok {
					return []nativeClockField{{nativeClockCallName(call.X), lhs.Name}}, true
				}
			case *build.IndexExpr:
				if key, ok := lhs.Y.(*build.StringExpr); ok {
					var fields []nativeClockField
					for _, kind := range s.receiver(stack[:i], lhs.X).bags {
						fields = append(fields, nativeClockField{kind, key.Value})
					}
					return fields, len(fields) > 0
				}
			}
		}
		return nil, false
	}
	return nil, false
}

func nativeClockSelectDefault(stack []build.Expr, key *build.StringExpr) bool {
	if key.Value != "//conditions:default" || len(stack) < 3 {
		return false
	}
	entry, ok := stack[len(stack)-1].(*build.KeyValueExpr)
	call, isCall := stack[len(stack)-3].(*build.CallExpr)
	return ok && entry.Key == key && isCall && nativeClockCallName(call.X) == "select"
}

func nativeClockFieldValue(expr build.Expr) (build.Expr, string) {
	switch value := expr.(type) {
	case *build.ParenExpr:
		return nativeClockFieldValue(value.X)
	case *build.IndexExpr:
		if key, ok := value.Y.(*build.StringExpr); ok {
			return value.X, key.Value
		}
	case *build.CallExpr:
		if dot, ok := value.X.(*build.DotExpr); ok && dot.Name == "setdefault" && (len(value.List) == 1 || len(value.List) == 2) {
			if key, ok := value.List[0].(*build.StringExpr); ok {
				return dot.X, key.Value
			}
		}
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
	scope := nativeClockScope{file: file, parsed: parsed, symbols: map[string]map[string]buildpb.Attribute_Discriminator{}, defs: map[string]*build.DefStmt{}}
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
	owners := map[build.Expr]string{}
	occurrences := map[string]int{}
	record := func(expr build.Expr, owner, kind, value string) {
		start, _ := expr.Span()
		items = append(items, nativeClockProtectedItem{owner, kind, value, start.Line})
	}
	build.Walk(parsed, func(expr build.Expr, stack []build.Expr) {
		owner := nativeClockBuildOwner(stack, expr, owners)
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
			owners[expr] = owner + "/def:" + value.Name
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
				owners[expr] = fmt.Sprintf("%s#%d", key, occurrences[key])
			default:
				owners[expr] = key
			}
			if scope.defs[kind] != nil {
				for arg, argument := range value.List {
					role := scope.positionalRole(kind, nativeClockPositionalIndex(value, argument), nativeClockElement, map[string]bool{})
					for _, field := range nativeClockFields {
						if role&nativeClockFieldRole(field) != 0 {
							record(argument, fmt.Sprintf("%s/argument:%d", owners[expr], arg), field, nativeClockBuildValue(argument))
						}
					}
				}
			}
			if dot, ok := value.X.(*build.DotExpr); ok && path.Base(file) != "MODULE.bazel" {
				if index, ok := dot.X.(*build.IndexExpr); ok && slices.Contains([]string{"append", "clear", "extend", "insert", "pop", "remove"}, dot.Name) {
					if key, ok := index.Y.(*build.StringExpr); ok && slices.Contains(nativeClockFields, key.Value) && scope.attributeEntries(scope.receiver(stack, index.X)) {
						record(expr, owner+nativeClockFieldBinding(index.X, key.Value), key.Value, nativeClockBuildValue(value))
					}
				}
				switch dot.Name {
				case "pop", "setdefault":
					if len(value.List) > 0 {
						if key, ok := value.List[0].(*build.StringExpr); ok && slices.Contains(nativeClockFields, key.Value) && scope.attributeEntries(scope.receiver(stack, dot.X)) {
							record(expr, owner+nativeClockFieldBinding(dot.X, key.Value), key.Value, nativeClockBuildValue(value))
						}
					}
				case "clear", "popitem":
					if len(value.List) == 0 && scope.receiver(stack, dot.X).bag {
						for _, field := range nativeClockFields {
							record(expr, owner+nativeClockFieldBinding(dot.X, field), field, nativeClockBuildValue(value))
						}
					}
				}
			}
			if file == "MODULE.bazel" && len(stack) == 1 {
				if ident, ok := value.X.(*build.Ident); ok && ident.Name == "module" {
					record(expr, owner, "root module declaration", nativeClockBuildValue(value))
				}
			}
		case *build.AssignExpr:
			name := nativeClockCallName(value.LHS)
			owners[expr] = owner + "/binding:" + name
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
			field, fieldOwner := name, owner+"/attribute:"+name
			if index, ok := value.LHS.(*build.IndexExpr); ok {
				field = ""
				if key, ok := index.Y.(*build.StringExpr); ok && scope.attributeEntries(scope.receiver(stack, index.X)) {
					field, fieldOwner = key.Value, owner+nativeClockFieldBinding(index.X, key.Value)
				}
			}
			if path.Base(file) != "MODULE.bazel" && slices.Contains(nativeClockFields, field) {
				record(value.RHS, fieldOwner, field, nativeClockBuildValue(value.RHS))
			}
			if binding, ok := value.LHS.(*build.Ident); ok && path.Base(file) != "MODULE.bazel" {
				local := true
				switch parent := stack[len(stack)-1].(type) {
				case *build.CallExpr:
					local = false
				case *build.DefStmt:
					local = !slices.Contains(parent.Params, build.Expr(value))
				}
				if local {
					role := scope.bindingRole(stack, binding.Name, nativeClockElement, map[string]bool{})
					for _, protected := range nativeClockFields {
						if protected != field && role&nativeClockFieldRole(protected) != 0 {
							record(value.RHS, owners[expr], protected, nativeClockBuildValue(value.RHS))
						}
					}
				}
			}
		case *build.KeyValueExpr:
			owners[expr] = owner + "/key:" + nativeClockBuildValue(value.Key)
			if _, typed := scope.dictFields(stack); !typed && path.Base(file) != "MODULE.bazel" {
				if key, ok := value.Key.(*build.StringExpr); ok && slices.Contains(nativeClockFields, key.Value) {
					record(value.Value, owners[expr], key.Value, nativeClockBuildValue(value.Value))
				}
			}
		case *build.LoadStmt:
			owners[expr] = owner + "/load"
		case *build.IfStmt:
			owners[expr] = owner + "/if:" + nativeClockBuildValue(value.Cond)
		case *build.ForStmt:
			owners[expr] = owner + "/for:" + nativeClockBuildValue(value.Vars) + ":" + nativeClockBuildValue(value.X)
		case *build.StringExpr:
			if nativeClockHasFoldedPath(value.Value) {
				record(expr, owner, "folded module path", value.Value)
			}
			role := scope.role(stack, expr, nativeClockElement, map[string]bool{})
			if !nativeClockSelectDefault(stack, value) {
				if label, ok := nativeClockSelfLabel(value.Value, pkg, role&nativeClockLabelRole != 0); ok {
					record(expr, owner, "carried label", label)
				}
			}
			for _, expansion := range nativeClockLocation.FindAllStringSubmatch(value.Value, -1) {
				if label, ok := nativeClockSelfLabel(strings.TrimSpace(expansion[1]), pkg, true); ok {
					record(expr, owner, "carried location label", label)
				}
			}
			if role&nativeClockDirectiveRole != 0 {
				for _, line := range strings.Split("# "+value.Value, "\n") {
					for _, directive := range nativeClockDirectiveLabels(line) {
						if !strings.HasPrefix(directive.label, "@") {
							continue
						}
						if label, ok := nativeClockSelfLabel(directive.label, pkg, true); ok {
							record(expr, owner+"/gazelle:"+directive.key, "Gazelle directive label", label)
						}
					}
				}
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
				comments(def.Body, owners[expr])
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
