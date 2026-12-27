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
	nativeClockDirective  = regexp.MustCompile(`^#\s*gazelle:(resolve|resolve_regexp)\s+(.*?)\s*$`)
	nativeClockLocation   = regexp.MustCompile(`\$\((?:location|locations|execpath|execpaths|rootpath|rootpaths|rlocationpath|rlocationpaths)\s+([^)]+)\)`)
)

type nativeClockProtectedItem struct {
	owner, kind, value string
	line               int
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

func nativeClockBuildLabelContext(file string, stack []build.Expr, expr build.Expr) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *build.LoadStmt:
			return parent.Module == expr
		case *build.KeyValueExpr:
			if key, ok := parent.Key.(*build.StringExpr); ok && parent.Key != expr && nativeClockLabelKey(key.Value) {
				return true
			}
		case *build.AssignExpr:
			if index, ok := parent.LHS.(*build.IndexExpr); ok {
				child := expr
				if i+1 < len(stack) {
					child = stack[i+1]
				}
				if key, ok := index.Y.(*build.StringExpr); ok && child == parent.RHS && nativeClockLabelKey(key.Value) {
					return true
				}
				continue
			}
			attr, ok := parent.LHS.(*build.Ident)
			if !ok {
				continue
			}
			if i > 0 {
				switch outer := stack[i-1].(type) {
				case *build.CallExpr:
					return nativeClockAttributeLabel(file, nativeClockCallName(outer.X), attr.Name)
				case *build.DefStmt:
					if slices.Contains(outer.Params, build.Expr(parent)) {
						return nativeClockForwardedLabel(file, outer, attr.Name)
					}
				}
			}
			return nativeClockAttributeLabel(file, "", attr.Name)
		case *build.CallExpr:
			name := nativeClockCallName(parent.X)
			if name == "Label" {
				return true
			}
			if name == "select" {
				if i+2 < len(stack) {
					if entry, ok := stack[i+2].(*build.KeyValueExpr); ok && entry.Key == expr {
						return true
					}
				}
				continue
			}
			if name == "exports_files" || name == "native.exports_files" {
				child := expr
				if i+1 < len(stack) {
					child = stack[i+1]
				}
				return len(parent.List) > 0 && parent.List[0] == child
			}
			return false
		}
	}
	return false
}

func nativeClockLabelKey(key string) bool {
	return tables.IsLabelArg[key] || slices.Contains([]string{"embed", "embedsrcs", "cdeps", "of"}, key)
}

func nativeClockAttributeLabel(file, kind, attr string) bool {
	if path.Base(file) == "MODULE.bazel" {
		return (kind == "go_deps.module_override" || kind == "go_deps.archive_override") && attr == "patches"
	}
	if kind == "" {
		return false
	}
	if tables.IsLabelArg[attr] && !tables.LabelDenylist[kind+"."+attr] || slices.Contains([]string{"embed", "embedsrcs", "cdeps", "of"}, attr) {
		return true
	}
	switch lang.TypeOf[attr] {
	case buildpb.Attribute_LABEL, buildpb.Attribute_LABEL_LIST, buildpb.Attribute_LABEL_LIST_DICT, buildpb.Attribute_LABEL_DICT_UNARY, buildpb.Attribute_LABEL_KEYED_STRING_DICT:
		return true
	case buildpb.Attribute_STRING, buildpb.Attribute_STRING_LIST, buildpb.Attribute_STRING_DICT, buildpb.Attribute_STRING_LIST_DICT:
		return false
	}
	return !slices.Contains([]string{"name", "visibility", "default_visibility", "tags", "importpath", "importmap", "gc_goopts"}, attr)
}

func nativeClockForwardedLabel(file string, def *build.DefStmt, param string) bool {
	label := false
	for _, stmt := range def.Body {
		build.Walk(stmt, func(expr build.Expr, _ []build.Expr) {
			call, ok := expr.(*build.CallExpr)
			if !ok {
				return
			}
			for _, arg := range call.List {
				if keyword, ok := arg.(*build.AssignExpr); ok {
					if attr, ok := keyword.LHS.(*build.Ident); ok && nativeClockForwards(keyword.RHS, param) {
						label = label || nativeClockAttributeLabel(file, nativeClockCallName(call.X), attr.Name)
					}
				}
			}
		})
	}
	return label
}

func nativeClockForwards(expr build.Expr, param string) bool {
	switch value := expr.(type) {
	case *build.Ident:
		return value.Name == param
	case *build.ParenExpr:
		return nativeClockForwards(value.X, param)
	case *build.BinaryExpr:
		return value.Op == "+" && (nativeClockForwards(value.X, param) || nativeClockForwards(value.Y, param))
	}
	return false
}

func nativeClockSelectDefault(stack []build.Expr, key *build.StringExpr) bool {
	if key.Value != "//conditions:default" || len(stack) < 3 {
		return false
	}
	entry, ok := stack[len(stack)-1].(*build.KeyValueExpr)
	call, isCall := stack[len(stack)-3].(*build.CallExpr)
	return ok && entry.Key == key && isCall && nativeClockCallName(call.X) == "select"
}

func nativeClockOverrideDirective(file string, stack []build.Expr) bool {
	if path.Base(file) != "MODULE.bazel" || len(stack) < 3 {
		return false
	}
	call, ok := stack[1].(*build.CallExpr)
	attr, isAttr := stack[2].(*build.AssignExpr)
	return ok && isAttr && slices.Contains([]string{"go_deps.gazelle_override", "go_deps.gazelle_default_attributes"}, nativeClockCallName(call.X)) && nativeClockCallName(attr.LHS) == "directives"
}

func nativeClockResolveDirective(comment string) (string, string, bool) {
	match := nativeClockDirective.FindStringSubmatch(comment)
	if match == nil {
		return "", "", false
	}
	fields := strings.Fields(match[2])
	if len(fields) != 3 && len(fields) != 4 {
		return "", "", false
	}
	if match[1] == "resolve_regexp" {
		if _, err := regexp.Compile(fields[len(fields)-2]); err != nil {
			return "", "", false
		}
	}
	return match[1] + ":" + strings.Join(fields[:len(fields)-1], " "), fields[len(fields)-1], true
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
			occurrences[key]++
			owners[expr] = fmt.Sprintf("%s#%d", key, occurrences[key])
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
				if key, ok := index.Y.(*build.StringExpr); ok {
					field, fieldOwner = key.Value, owners[expr]
				}
			}
			if path.Base(file) != "MODULE.bazel" && slices.Contains([]string{"name", "visibility", "default_visibility"}, field) {
				record(value.RHS, fieldOwner, field, nativeClockBuildValue(value.RHS))
			}
		case *build.KeyValueExpr:
			owners[expr] = owner + "/key:" + nativeClockBuildValue(value.Key)
			if key, ok := value.Key.(*build.StringExpr); ok && path.Base(file) != "MODULE.bazel" && slices.Contains([]string{"name", "visibility", "default_visibility"}, key.Value) {
				record(value.Value, owners[expr], key.Value, nativeClockBuildValue(value.Value))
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
			if !nativeClockSelectDefault(stack, value) {
				if label, ok := nativeClockSelfLabel(value.Value, pkg, nativeClockBuildLabelContext(file, stack, expr)); ok {
					record(expr, owner, "carried label", label)
				}
			}
			for _, expansion := range nativeClockLocation.FindAllStringSubmatch(value.Value, -1) {
				if label, ok := nativeClockSelfLabel(strings.TrimSpace(expansion[1]), pkg, true); ok {
					record(expr, owner, "carried location label", label)
				}
			}
			if nativeClockOverrideDirective(file, stack) {
				for _, line := range strings.Split("# "+value.Value, "\n") {
					if key, target, ok := nativeClockResolveDirective(line); ok && strings.HasPrefix(target, "@") {
						if label, ok := nativeClockSelfLabel(target, pkg, true); ok {
							record(expr, owner+"/gazelle:"+key, "Gazelle resolve label", label)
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
					key, target, ok := nativeClockResolveDirective(comment.Token)
					if !ok {
						continue
					}
					if label, ok := nativeClockSelfLabel(target, pkg, true); ok {
						items = append(items, nativeClockProtectedItem{owner + "/gazelle:" + key, "Gazelle resolve label", label, comment.Start.Line})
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
