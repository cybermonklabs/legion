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
	"golang.org/x/mod/modfile"
)

var (
	nativeClockFullIndex      = regexp.MustCompile(`^index ([0-9a-f]{40}|[0-9a-f]{64})\.\.([0-9a-f]{40}|[0-9a-f]{64}) (100644|100755)$`)
	nativeClockPatchHunk      = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$`)
	nativeClockQuotedPath     = regexp.MustCompile(`^"([^"\\]|\\([abfnrtv\\"]|[0-3][0-7]{2}))*"$`)
	nativeClockFoldedPath     = regexp.MustCompile(`github\.com/sjawhar/(envoy|legion)($|[^\w.-]|\.(?:$|[^\w]))|(^|[^\w.-])census($|[^\w-])`)
	nativeClockCarriedLabel   = regexp.MustCompile("(^|[\\s\"'`(\\[{,=])((@@?(legion\\+?)?)?//:?|:)[\\w.]")
	nativeClockGoCarriedLabel = regexp.MustCompile("[\\s\"'`(\\[{,=](@@?(legion\\+?)?)?//:?[\\w.]")
	nativeClockGoCommentNote  = regexp.MustCompile(`(^|\s)//(go:|nolint|lint:|\s*)`)
	nativeClockProtectedAttr  = regexp.MustCompile(`\b(name|visibility|default_visibility)\s*=(?:[^=]|$)`)
	nativeClockOutsideLabel   = regexp.MustCompile(`^@@?([\w.+~-]+)//`)
	nativeClockKeepComment    = regexp.MustCompile(`^#\s*keep\b`)
	nativeClockGazelleResolve = regexp.MustCompile(`gazelle:resolve(?:_regexp)?\s.*?(\S+)\s*$`)
	nativeClockDepAttrs       = map[string]bool{"deps": true, "data": true, "srcs": true, "embedsrcs": true}
)

type nativeClockChangedLine struct {
	line int
	text string
}

type nativeClockRemainder struct {
	text string
	line int
	expr build.Expr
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
		file, versions, changed, err := nativeClockPatchFiles(lines[first:last])
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s:1: %v", file, err))
		} else if seen[file] {
			problems = append(problems, file+":1: repeated git diff path")
		} else {
			seen[file] = true
			if problem := nativeClockCompareFile(file, versions, changed); problem != "" {
				problems = append(problems, problem)
			}
		}
		first = last
	}
	return problems
}

func nativeClockPatchFiles(section []string) (string, [2][]byte, [2][]nativeClockChangedLine, error) {
	file := "patch"
	var versions [2][]byte
	var changedLines [2][]nativeClockChangedLine
	fail := func(reason string) (string, [2][]byte, [2][]nativeClockChangedLine, error) {
		return file, versions, changedLines, fmt.Errorf("%s", reason)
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
			if line[0] != ' ' {
				changedLines[side] = append(changedLines[side], nativeClockChangedLine{line: counts[side], text: line[1:]})
			}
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
	return file, versions, changedLines, nil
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

func nativeClockCompareFile(file string, versions [2][]byte, changed [2][]nativeClockChangedLine) string {
	for side := range changed {
		for _, ch := range changed[side] {
			if what := nativeClockForbiddenLine(file, ch.text); what != "" {
				return fmt.Sprintf("%s:%d: changes a line that holds %s: %s", file, ch.line, what, strings.TrimSpace(ch.text))
			}
		}
	}
	var rest [2][]nativeClockRemainder
	var fileType build.FileType
	for side, data := range versions {
		items, kind, err := nativeClockStripFile(file, data)
		if err != nil {
			return fmt.Sprintf("%s:1: cannot parse file version %d: %v", file, side+1, err)
		}
		rest[side] = items
		fileType = kind
	}
	return nativeClockCompareRemainder(file, rest[0], rest[1], fileType, changed)
}

func nativeClockForbiddenLine(file, line string) string {
	base := path.Base(file)
	clean := strings.NewReplacer(`"//conditions:default"`, "", `'//conditions:default'`, "").Replace(line)
	switch {
	case nativeClockFoldedPath.MatchString(line):
		return "a folded module's path"
	case strings.HasSuffix(base, ".go"):
		if nativeClockGoCarriedLabel.MatchString(nativeClockGoCommentNote.ReplaceAllString(clean, "$1 ")) {
			return "a carried label"
		}
	case strings.HasPrefix(base, "go."):
	case nativeClockCarriedLabel.MatchString(clean):
		return "a carried label"
	case base != "MODULE.bazel" && nativeClockProtectedAttr.MatchString(line):
		return "a name or a visibility"
	}
	return ""
}

func nativeClockStripFile(file string, data []byte) ([]nativeClockRemainder, build.FileType, error) {
	switch nativeClockFileKind(file) {
	case "module":
		items, err := nativeClockStripModule(file, data)
		return items, build.TypeDefault, err
	case "sum":
		return nil, build.TypeDefault, nil
	case "go":
		items, err := nativeClockStripGo(file, data)
		return items, build.TypeDefault, err
	case "build":
		parsed, err := build.Parse(file, data)
		if err != nil {
			return nil, build.TypeDefault, err
		}
		return nativeClockStripStarlark(parsed, path.Base(file) == "MODULE.bazel"), parsed.Type, nil
	default:
		return nil, build.TypeDefault, fmt.Errorf("not a BUILD, module, .bzl or Go file")
	}
}

func nativeClockStripGo(file string, data []byte) ([]nativeClockRemainder, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var rest []nativeClockRemainder
	ast.Inspect(parsed, func(node ast.Node) bool {
		lit, ok := node.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if nativeClockForbiddenLine(file, strconv.Quote(value)) != "" {
			rest = append(rest, nativeClockRemainder{
				text: strconv.Quote(value),
				line: fset.Position(lit.Pos()).Line,
			})
		}
		return true
	})
	return rest, nil
}

func nativeClockStripModule(file string, data []byte) ([]nativeClockRemainder, error) {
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
	var rest []nativeClockRemainder
	keep := func(kind string, tokens []string, comments *modfile.Comments, line int) {
		text := kind + " " + strings.TrimPrefix(strings.Join(tokens, " "), kind+" ")
		if slices.Contains([]string{"require", "exclude", "retract", "go", "toolchain"}, kind) && !nativeClockFoldedPath.MatchString(text) {
			return
		}
		for _, c := range slices.Concat(comments.Before, comments.Suffix, comments.After) {
			text += " " + c.Token
		}
		rest = append(rest, nativeClockRemainder{text: text, line: line})
	}
	for _, stmt := range syntax.Stmt {
		switch stmt := stmt.(type) {
		case *modfile.Line:
			if len(stmt.Token) > 0 {
				keep(stmt.Token[0], stmt.Token, stmt.Comment(), stmt.Start.Line)
			}
		case *modfile.LineBlock:
			if len(stmt.Token) == 0 {
				continue
			}
			kind := stmt.Token[0]
			before := len(rest)
			for _, line := range stmt.Line {
				keep(kind, line.Token, line.Comment(), line.Start.Line)
			}
			if len(rest) > before {
				var header []string
				for _, c := range slices.Concat(stmt.Before, stmt.Suffix, stmt.After) {
					header = append(header, c.Token)
				}
				if len(header) > 0 {
					rest = slices.Insert(rest, before, nativeClockRemainder{
						text: kind + " " + strings.Join(header, " "),
						line: stmt.Start.Line,
					})
				}
			}
		}
	}
	return rest, nil
}

func nativeClockCommentGroups(expr build.Expr) []*build.Comments {
	groups := []*build.Comments{expr.Comment()}
	switch expr := expr.(type) {
	case *build.CallExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.ListExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.DictExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.TupleExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.ParenExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.SetExpr:
		groups = append(groups, &expr.End.Comments)
	case *build.Comprehension:
		groups = append(groups, &expr.End.Comments)
	case *build.LoadStmt:
		groups = append(groups, &expr.Rparen.Comments)
	}
	return groups
}

func nativeClockHasKeep(expr build.Expr) bool {
	kept := false
	build.Walk(expr, func(node build.Expr, _ []build.Expr) {
		if kept {
			return
		}
		for _, comments := range nativeClockCommentGroups(node) {
			if slices.ContainsFunc(slices.Concat(comments.Before, comments.Suffix, comments.After), func(c build.Comment) bool {
				return nativeClockKeepComment.MatchString(c.Token)
			}) {
				kept = true
				return
			}
		}
	})
	return kept
}

func nativeClockIsOutsideLabelValue(value string) bool {
	match := nativeClockOutsideLabel.FindStringSubmatch(value)
	return match != nil && match[1] != "legion" && match[1] != "legion+"
}

func nativeClockIsOutsideLabel(expr build.Expr) bool {
	lit, ok := expr.(*build.StringExpr)
	return ok && !nativeClockHasKeep(expr) && nativeClockIsOutsideLabelValue(lit.Value)
}

func nativeClockStripStarlark(parsed *build.File, module bool) []nativeClockRemainder {
	var directives []nativeClockRemainder
	stripComments := func(comments *build.Comments) {
		for _, group := range []*[]build.Comment{&comments.Before, &comments.Suffix, &comments.After} {
			*group = slices.DeleteFunc(slices.Clone(*group), func(c build.Comment) bool {
				if nativeClockKeepComment.MatchString(c.Token) {
					return false
				}
				match := nativeClockGazelleResolve.FindStringSubmatch(c.Token)
				outside := match != nil && nativeClockIsOutsideLabelValue(match[1])
				if strings.Contains(c.Token, "gazelle:") && !outside {
					directives = append(directives, nativeClockRemainder{text: c.Token, line: c.Start.Line})
				}
				return true
			})
		}
	}
	stripComments(parsed.Comment())
	build.Walk(parsed, func(node build.Expr, _ []build.Expr) {
		for _, comments := range nativeClockCommentGroups(node) {
			stripComments(comments)
		}
	})
	for _, stmt := range parsed.Stmt {
		if load, ok := stmt.(*build.LoadStmt); ok && nativeClockIsOutsideLabel(load.Module) {
			load.Module.Value = "@outside"
		}
	}
	if module {
		parsed.Stmt = slices.DeleteFunc(parsed.Stmt, func(stmt build.Expr) bool {
			call, ok := stmt.(*build.CallExpr)
			return ok && !nativeClockHasKeep(call) && nativeClockIsOutsideModuleCall(call)
		})
	} else {
		build.Walk(parsed, func(node build.Expr, _ []build.Expr) {
			call, ok := node.(*build.CallExpr)
			if !ok {
				return
			}
			call.List = slices.DeleteFunc(call.List, func(arg build.Expr) bool {
				assign, ok := arg.(*build.AssignExpr)
				if !ok {
					return false
				}
				key, _ := assign.LHS.(*build.Ident)
				switch {
				case key == nil:
					return false
				case key.Name == "tags":
					assign.RHS = nativeClockStripList(assign.RHS, func(elem build.Expr) bool {
						_, ok := elem.(*build.StringExpr)
						return ok
					})
					return nativeClockEmptyList(assign.RHS)
				case nativeClockDepAttrs[key.Name]:
					assign.RHS = nativeClockStripList(assign.RHS, nativeClockIsOutsideLabel)
					return nativeClockEmptyList(assign.RHS) && !nativeClockHasKeep(assign)
				default:
					return false
				}
			})
		})
	}
	rest := directives
	appendFileComments := func(comments []build.Comment) {
		for _, c := range comments {
			rest = append(rest, nativeClockRemainder{text: c.Token, line: c.Start.Line})
		}
	}
	appendFileComments(parsed.Comment().Before)
	appendFileComments(parsed.Comment().Suffix)
	for _, stmt := range parsed.Stmt {
		text := nativeClockFormatExpr(stmt, parsed.Type)
		if text == "" {
			continue
		}
		start, _ := stmt.Span()
		rest = append(rest, nativeClockRemainder{
			text: text,
			line: start.Line,
			expr: stmt,
		})
	}
	appendFileComments(parsed.Comment().After)
	return rest
}

func nativeClockFormatExpr(expr build.Expr, fileType build.FileType) string {
	lines := strings.Split(build.FormatString(&build.File{Type: fileType, Stmt: []build.Expr{expr}}), "\n")
	lines = slices.DeleteFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" })
	return strings.Join(lines, "\n")
}

func nativeClockEmptyList(expr build.Expr) bool {
	list, ok := expr.(*build.ListExpr)
	return ok && len(list.List) == 0
}

func nativeClockStripList(expr build.Expr, drop func(build.Expr) bool) build.Expr {
	switch expr := expr.(type) {
	case *build.ListExpr:
		expr.List = slices.DeleteFunc(slices.Clone(expr.List), drop)
	case *build.BinaryExpr:
		if expr.Op == "+" {
			expr.X, expr.Y = nativeClockStripList(expr.X, drop), nativeClockStripList(expr.Y, drop)
			if nativeClockEmptyList(expr.X) && !nativeClockHasKeep(expr.X) {
				return expr.Y
			}
			if nativeClockEmptyList(expr.Y) && !nativeClockHasKeep(expr.Y) {
				return expr.X
			}
		}
	case *build.CallExpr:
		if name, ok := expr.X.(*build.Ident); ok && name.Name == "select" && len(expr.List) == 1 {
			if dict, ok := expr.List[0].(*build.DictExpr); ok {
				empty := true
				for _, entry := range dict.List {
					entry.Value = nativeClockStripList(entry.Value, drop)
					key, _ := entry.Key.(*build.StringExpr)
					empty = empty && nativeClockEmptyList(entry.Value) && !nativeClockHasKeep(entry) &&
						key != nil && (key.Value == "//conditions:default" || nativeClockIsOutsideLabel(key))
				}
				if empty && !nativeClockHasKeep(expr) {
					return &build.ListExpr{}
				}
			}
		}
	}
	return expr
}

func nativeClockOnlyOutsideLabels(expr build.Expr) bool {
	switch expr := expr.(type) {
	case *build.ListExpr:
		return !slices.ContainsFunc(expr.List, func(elem build.Expr) bool {
			return !nativeClockIsOutsideLabel(elem)
		})
	case *build.BinaryExpr:
		return expr.Op == "+" && nativeClockOnlyOutsideLabels(expr.X) && nativeClockOnlyOutsideLabels(expr.Y)
	case *build.CallExpr:
		if name, ok := expr.X.(*build.Ident); ok && name.Name == "select" && len(expr.List) == 1 {
			if dict, ok := expr.List[0].(*build.DictExpr); ok && !nativeClockHasKeep(expr) {
				for _, entry := range dict.List {
					key, _ := entry.Key.(*build.StringExpr)
					if key == nil || (key.Value != "//conditions:default" && !nativeClockIsOutsideLabel(key)) || !nativeClockOnlyOutsideLabels(entry.Value) {
						return false
					}
				}
				return true
			}
		}
	}
	return false
}

func nativeClockIsOutsideModuleCall(call *build.CallExpr) bool {
	name := build.FormatString(call.X)
	if name != "bazel_dep" && name != "use_repo" && !strings.HasPrefix(name, "go_deps.") {
		return false
	}
	outside := true
	build.Walk(call, func(node build.Expr, _ []build.Expr) {
		if !outside {
			return
		}
		if lit, ok := node.(*build.StringExpr); ok {
			match := nativeClockGazelleResolve.FindStringSubmatch(lit.Value)
			if match != nil && !nativeClockIsOutsideLabelValue(match[1]) {
				outside = false
				return
			}
		}
		if assign, ok := node.(*build.AssignExpr); ok {
			if key, ok := assign.LHS.(*build.Ident); ok && key.Name == "patches" {
				if !nativeClockOnlyOutsideLabels(assign.RHS) {
					outside = false
				}
			}
		}
	})
	return outside
}

func nativeClockRemainderLine(item nativeClockRemainder, changed []nativeClockChangedLine) int {
	if item.expr != nil {
		start, end := item.expr.Span()
		for _, ch := range changed {
			if ch.line >= start.Line && ch.line <= end.Line {
				return ch.line
			}
		}
	}
	return max(1, item.line)
}

func nativeClockCompareRemainder(file string, before, after []nativeClockRemainder, fileType build.FileType, changed [2][]nativeClockChangedLine) string {
	for i := range max(len(before), len(after)) {
		if i < len(before) && i < len(after) && before[i].text == after[i].text {
			continue
		}
		if i >= len(after) || i+1 < len(before) && before[i+1].text == after[i].text {
			line := nativeClockRemainderLine(before[i], changed[0])
			return fmt.Sprintf("%s:%d: changes more than a dependency change needs: removed %q", file, line, nativeClockFirstLine(before[i].text))
		}
		if i >= len(before) || i+1 < len(after) && before[i].text == after[i+1].text {
			line := nativeClockRemainderLine(after[i], changed[1])
			return fmt.Sprintf("%s:%d: changes more than a dependency change needs: added %q", file, line, nativeClockFirstLine(after[i].text))
		}
		line := after[i].line
		if before[i].expr != nil && after[i].expr != nil {
			line = nativeClockFirstDiffLine(before[i].expr, after[i].expr, fileType)
		}
		line = max(1, line)
		return fmt.Sprintf("%s:%d: changes more than a dependency change needs: %q became %q", file, line, nativeClockFirstLine(before[i].text), nativeClockFirstLine(after[i].text))
	}
	return ""
}

func nativeClockFirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func nativeClockFirstDiffLine(before, after build.Expr, fileType build.FileType) int {
	diffSlice := func(oldList, newList []build.Expr) (int, bool) {
		for i := range max(len(oldList), len(newList)) {
			if i >= len(newList) {
				start, _ := oldList[i].Span()
				return start.Line, true
			}
			if i >= len(oldList) {
				start, _ := newList[i].Span()
				return start.Line, true
			}
			if nativeClockFormatExpr(oldList[i], fileType) != nativeClockFormatExpr(newList[i], fileType) {
				if i+1 < len(oldList) && nativeClockFormatExpr(oldList[i+1], fileType) == nativeClockFormatExpr(newList[i], fileType) {
					start, _ := oldList[i].Span()
					return start.Line, true
				}
				if i+1 < len(newList) && nativeClockFormatExpr(oldList[i], fileType) == nativeClockFormatExpr(newList[i+1], fileType) {
					start, _ := newList[i].Span()
					return start.Line, true
				}
				return nativeClockFirstDiffLine(oldList[i], newList[i], fileType), true
			}
		}
		return 0, false
	}
	switch a := before.(type) {
	case *build.LoadStmt:
		if b, ok := after.(*build.LoadStmt); ok {
			if nativeClockFormatExpr(a.Module, fileType) != nativeClockFormatExpr(b.Module, fileType) {
				return nativeClockFirstDiffLine(a.Module, b.Module, fileType)
			}
			oldTo := make([]build.Expr, len(a.To))
			for i, ident := range a.To {
				oldTo[i] = ident
			}
			newTo := make([]build.Expr, len(b.To))
			for i, ident := range b.To {
				newTo[i] = ident
			}
			if line, found := diffSlice(oldTo, newTo); found {
				return line
			}
			oldFrom := make([]build.Expr, len(a.From))
			for i, ident := range a.From {
				oldFrom[i] = ident
			}
			newFrom := make([]build.Expr, len(b.From))
			for i, ident := range b.From {
				newFrom[i] = ident
			}
			if line, found := diffSlice(oldFrom, newFrom); found {
				return line
			}
		}
	case *build.CallExpr:
		if b, ok := after.(*build.CallExpr); ok {
			if nativeClockFormatExpr(a.X, fileType) != nativeClockFormatExpr(b.X, fileType) {
				return nativeClockFirstDiffLine(a.X, b.X, fileType)
			}
			if line, found := diffSlice(a.List, b.List); found {
				return line
			}
		}
	case *build.AssignExpr:
		if b, ok := after.(*build.AssignExpr); ok && a.Op == b.Op {
			if nativeClockFormatExpr(a.LHS, fileType) != nativeClockFormatExpr(b.LHS, fileType) {
				return nativeClockFirstDiffLine(a.LHS, b.LHS, fileType)
			}
			if nativeClockFormatExpr(a.RHS, fileType) != nativeClockFormatExpr(b.RHS, fileType) {
				return nativeClockFirstDiffLine(a.RHS, b.RHS, fileType)
			}
		}
	case *build.ListExpr:
		if b, ok := after.(*build.ListExpr); ok {
			if line, found := diffSlice(a.List, b.List); found {
				return line
			}
		}
	case *build.TupleExpr:
		if b, ok := after.(*build.TupleExpr); ok {
			if line, found := diffSlice(a.List, b.List); found {
				return line
			}
		}
	case *build.DictExpr:
		if b, ok := after.(*build.DictExpr); ok {
			oldList := make([]build.Expr, len(a.List))
			for i, entry := range a.List {
				oldList[i] = entry
			}
			newList := make([]build.Expr, len(b.List))
			for i, entry := range b.List {
				newList[i] = entry
			}
			if line, found := diffSlice(oldList, newList); found {
				return line
			}
		}
	case *build.KeyValueExpr:
		if b, ok := after.(*build.KeyValueExpr); ok {
			if nativeClockFormatExpr(a.Key, fileType) != nativeClockFormatExpr(b.Key, fileType) {
				return nativeClockFirstDiffLine(a.Key, b.Key, fileType)
			}
			if nativeClockFormatExpr(a.Value, fileType) != nativeClockFormatExpr(b.Value, fileType) {
				return nativeClockFirstDiffLine(a.Value, b.Value, fileType)
			}
		}
	case *build.BinaryExpr:
		if b, ok := after.(*build.BinaryExpr); ok && a.Op == b.Op {
			if nativeClockFormatExpr(a.X, fileType) != nativeClockFormatExpr(b.X, fileType) {
				return nativeClockFirstDiffLine(a.X, b.X, fileType)
			}
			if nativeClockFormatExpr(a.Y, fileType) != nativeClockFormatExpr(b.Y, fileType) {
				return nativeClockFirstDiffLine(a.Y, b.Y, fileType)
			}
		}
	case *build.DefStmt:
		if b, ok := after.(*build.DefStmt); ok && a.Name == b.Name {
			if line, found := diffSlice(a.Params, b.Params); found {
				return line
			}
			if line, found := diffSlice(a.Body, b.Body); found {
				return line
			}
		}
	case *build.IfStmt:
		if b, ok := after.(*build.IfStmt); ok {
			if nativeClockFormatExpr(a.Cond, fileType) != nativeClockFormatExpr(b.Cond, fileType) {
				return nativeClockFirstDiffLine(a.Cond, b.Cond, fileType)
			}
			if line, found := diffSlice(a.True, b.True); found {
				return line
			}
			if line, found := diffSlice(a.False, b.False); found {
				return line
			}
		}
	case *build.ForStmt:
		if b, ok := after.(*build.ForStmt); ok {
			if nativeClockFormatExpr(a.Vars, fileType) != nativeClockFormatExpr(b.Vars, fileType) {
				return nativeClockFirstDiffLine(a.Vars, b.Vars, fileType)
			}
			if nativeClockFormatExpr(a.X, fileType) != nativeClockFormatExpr(b.X, fileType) {
				return nativeClockFirstDiffLine(a.X, b.X, fileType)
			}
			if line, found := diffSlice(a.Body, b.Body); found {
				return line
			}
		}
	}
	start, _ := after.Span()
	if start.Line > 0 {
		return start.Line
	}
	start, _ = before.Span()
	return start.Line
}
