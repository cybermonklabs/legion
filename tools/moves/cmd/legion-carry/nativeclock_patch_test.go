package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"hash"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"golang.org/x/mod/modfile"
)

type nativeClockKind uint8

const (
	nativeClockKindInvalid nativeClockKind = iota
	nativeClockKindBuild
	nativeClockKindModuleBazel
	nativeClockKindGoMod
	nativeClockKindGoWork
	nativeClockKindSum
	nativeClockKindGo
)

var (
	nativeClockFullIndex      = regexp.MustCompile(`^index ([0-9a-f]{40}|[0-9a-f]{64})\.\.([0-9a-f]{40}|[0-9a-f]{64}) (100644|100755)$`)
	nativeClockPatchHunk      = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$`)
	nativeClockQuotedPath     = regexp.MustCompile(`^"([^"\\]|\\([abfnrtv\\"]|[0-3][0-7]{2}))*"$`)
	nativeClockFoldedPath     = regexp.MustCompile(`github\.com/sjawhar/(envoy|legion)($|[^\w.-]|\.(?:$|[^\w]))|(^|[^\w.-])census($|[^\w-])`)
	nativeClockCarriedLabel   = regexp.MustCompile("(^|[\\s\"'`(\\[{,=])((@@?(legion\\+?)?)?//:?|:)[\\w.]")
	nativeClockGoCarriedLabel = regexp.MustCompile("(^|[\\s\"'`(\\[{,=])(@@?(legion\\+?)?)?//:?[\\w.]")
	nativeClockGoDirective    = regexp.MustCompile(`^(?:go:[^\s/]*|nolint[^\s/]*|lint:[^\s/]*|line(?:\s|$))`)
	nativeClockGoCommentLabel = regexp.MustCompile(`^(?::[\w.]|[\w.-]+/[\w.])`)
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
		file, kind, versions, changed, err := nativeClockPatchFiles(lines[first:last])
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s:1: %v", file, err))
		} else if seen[file] {
			problems = append(problems, file+":1: repeated git diff path")
		} else {
			seen[file] = true
			if problem := nativeClockCompareFile(file, kind, versions, changed); problem != "" {
				problems = append(problems, problem)
			}
		}
		first = last
	}
	return problems
}

func nativeClockPatchFiles(section []string) (string, nativeClockKind, [2][]byte, [2][]nativeClockChangedLine, error) {
	file := "patch"
	var versions [2][]byte
	var changedLines [2][]nativeClockChangedLine
	fail := func(reason string) (string, nativeClockKind, [2][]byte, [2][]nativeClockChangedLine, error) {
		return file, nativeClockKindInvalid, versions, changedLines, fmt.Errorf("%s", reason)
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
	kind := nativeClockFileKind(file)
	if kind == nativeClockKindInvalid {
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
		var h hash.Hash
		if len(index[1+side]) == 40 {
			h = sha1.New()
		} else {
			h = sha256.New()
		}
		fmt.Fprintf(h, "blob %d\x00", len(data))
		h.Write(data)
		if fmt.Sprintf("%x", h.Sum(nil)) != index[1+side] {
			return fail(fmt.Sprintf("file version %d does not match its complete Git blob id", side+1))
		}
	}
	return file, kind, versions, changedLines, nil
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

func nativeClockFileKind(file string) nativeClockKind {
	switch base := path.Base(file); {
	case base == "MODULE.bazel":
		return nativeClockKindModuleBazel
	case base == "BUILD.bazel" || base == "BUILD" || strings.HasSuffix(base, ".bzl"):
		return nativeClockKindBuild
	case base == "go.mod":
		return nativeClockKindGoMod
	case base == "go.work":
		return nativeClockKindGoWork
	case base == "go.sum" || base == "go.work.sum":
		return nativeClockKindSum
	case strings.HasSuffix(base, ".go"):
		return nativeClockKindGo
	}
	return nativeClockKindInvalid
}

func nativeClockCompareFile(file string, kind nativeClockKind, versions [2][]byte, changed [2][]nativeClockChangedLine) string {
	for side := range changed {
		if line, what := nativeClockForbiddenChange(kind, versions[side], changed[side]); what != "" {
			i := slices.IndexFunc(changed[side], func(ch nativeClockChangedLine) bool { return ch.line == line })
			return fmt.Sprintf("%s:%d: changes a line that holds %s: %s", file, line, what, strings.TrimSpace(changed[side][i].text))
		}
	}
	var rest [2][]nativeClockRemainder
	for side, data := range versions {
		items, err := nativeClockStripFile(file, kind, data)
		if err != nil {
			return fmt.Sprintf("%s:1: cannot parse file version %d: %v", file, side+1, err)
		}
		rest[side] = items
	}
	return nativeClockCompareRemainder(file, rest[0], rest[1], changed)
}

func nativeClockCleanSelectDefault(text string) string {
	return strings.NewReplacer(`"//conditions:default"`, "", `'//conditions:default'`, "").Replace(text)
}

func nativeClockForbiddenChange(kind nativeClockKind, data []byte, changed []nativeClockChangedLine) (int, string) {
	for _, ch := range changed {
		if what := nativeClockForbiddenLine(kind, ch.text); what != "" {
			return ch.line, what
		}
	}
	if kind == nativeClockKindGo {
		return nativeClockForbiddenGoTokens(data, changed)
	}
	return 0, ""
}

func nativeClockForbiddenLine(kind nativeClockKind, line string) string {
	if nativeClockFoldedPath.MatchString(line) {
		return "a folded module's path"
	}
	if kind != nativeClockKindBuild && kind != nativeClockKindModuleBazel {
		return ""
	}
	if nativeClockCarriedLabel.MatchString(nativeClockCleanSelectDefault(line)) {
		return "a carried label"
	}
	if kind == nativeClockKindBuild && nativeClockProtectedAttr.MatchString(line) {
		return "a name or a visibility"
	}
	return ""
}

func nativeClockGoCommentText(lit string) string {
	rest, ok := strings.CutPrefix(lit, "//")
	if !ok {
		return strings.TrimSuffix(strings.TrimPrefix(lit, "/*"), "*/")
	}
	if marker := nativeClockGoDirective.FindString(rest); marker != "" {
		return rest[len(marker):]
	}
	if nativeClockGoCommentLabel.MatchString(rest) {
		return lit
	}
	return rest
}

func nativeClockForbiddenGoTokens(data []byte, changed []nativeClockChangedLine) (int, string) {
	isChanged := map[int]bool{}
	for _, ch := range changed {
		isChanged[ch.line] = true
	}
	fset := token.NewFileSet()
	tf := fset.AddFile("", fset.Base(), len(data))
	var sc scanner.Scanner
	sc.Init(tf, data, nil, scanner.ScanComments)
	for {
		pos, tok, lit := sc.Scan()
		var segments []string
		switch tok {
		case token.EOF:
			return 0, ""
		case token.STRING:
			decoded, err := strconv.Unquote(lit)
			if err != nil {
				continue
			}
			segments = strings.Split(decoded, "\n")
		case token.COMMENT:
			segments = strings.Split(nativeClockGoCommentText(lit), "\n")
		default:
			continue
		}
		start := tf.PositionFor(pos, false).Line
		for i, segment := range segments {
			line := start
			if len(segments) == strings.Count(lit, "\n")+1 {
				line = start + i
			}
			if !isChanged[line] {
				continue
			}
			if nativeClockFoldedPath.MatchString(segment) {
				return line, "a folded module's path"
			}
			clean := nativeClockCleanSelectDefault(segment)
			if tok == token.STRING {
				clean = strings.ReplaceAll(clean, "//conditions:default", "")
			}
			if nativeClockGoCarriedLabel.MatchString(clean) {
				return line, "a carried label"
			}
		}
	}
}

func nativeClockStripFile(file string, kind nativeClockKind, data []byte) ([]nativeClockRemainder, error) {
	switch kind {
	case nativeClockKindGoMod, nativeClockKindGoWork:
		return nativeClockStripModule(file, kind, data)
	case nativeClockKindSum:
		return nil, nil
	case nativeClockKindGo:
		if _, err := parser.ParseFile(token.NewFileSet(), file, data, parser.SkipObjectResolution); err != nil {
			return nil, err
		}
		return nil, nil
	case nativeClockKindBuild:
		parsed, err := build.Parse(file, data)
		if err != nil {
			return nil, err
		}
		return nativeClockStripBuild(parsed), nil
	case nativeClockKindModuleBazel:
		parsed, err := build.Parse(file, data)
		if err != nil {
			return nil, err
		}
		return nativeClockStripModuleBazel(parsed), nil
	default:
		return nil, fmt.Errorf("not a BUILD, module, .bzl or Go file")
	}
}

func nativeClockStripModule(file string, kind nativeClockKind, data []byte) ([]nativeClockRemainder, error) {
	var syntax *modfile.FileSyntax
	if kind == nativeClockKindGoWork {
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
	keep := func(directive string, args []string, comments *modfile.Comments, line int) {
		text := strings.TrimSpace(directive + " " + strings.Join(args, " "))
		if slices.Contains([]string{"require", "exclude", "retract", "go", "toolchain"}, directive) && !nativeClockFoldedPath.MatchString(text) {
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
				keep(stmt.Token[0], stmt.Token[1:], stmt.Comment(), stmt.Start.Line)
			}
		case *modfile.LineBlock:
			if len(stmt.Token) == 0 {
				continue
			}
			directive := stmt.Token[0]
			before := len(rest)
			for _, line := range stmt.Line {
				keep(directive, line.Token, line.Comment(), line.Start.Line)
			}
			if len(rest) > before {
				var header []string
				for _, c := range slices.Concat(stmt.Before, stmt.Suffix, stmt.After) {
					header = append(header, c.Token)
				}
				if len(header) > 0 {
					rest = slices.Insert(rest, before, nativeClockRemainder{
						text: directive + " " + strings.Join(header, " "),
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
	case *build.IfStmt:
		groups = append(groups, &expr.ElsePos.Comments)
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

func nativeClockSelectDict(expr build.Expr) (*build.DictExpr, bool) {
	call, ok := expr.(*build.CallExpr)
	if !ok || len(call.List) != 1 {
		return nil, false
	}
	name, ok := call.X.(*build.Ident)
	if !ok || name.Name != "select" {
		return nil, false
	}
	dict, ok := call.List[0].(*build.DictExpr)
	return dict, ok
}

func nativeClockIsDefaultKey(expr build.Expr) bool {
	key, ok := expr.(*build.StringExpr)
	return ok && key.Value == "//conditions:default"
}

func nativeClockSpecializes(specific, general *build.KeyValueExpr) bool {
	key, ok := specific.Key.(*build.StringExpr)
	other, otherOK := general.Key.(*build.StringExpr)
	if !ok || !otherOK {
		return false
	}
	pkg, name, _ := strings.Cut(key.Value, ":")
	otherPkg, otherName, otherFound := strings.Cut(other.Value, ":")
	first, _, split := strings.Cut(name, "_")
	return otherFound && split && pkg == otherPkg && (otherName == first || otherName == name[strings.LastIndex(name, "_")+1:])
}

func nativeClockStripSelect(expr build.Expr, dict *build.DictExpr, drop func(build.Expr) bool) build.Expr {
	emptyDefault := false
	for _, entry := range dict.List {
		entry.Value = nativeClockStripList(entry.Value, drop)
		emptyDefault = emptyDefault || nativeClockIsDefaultKey(entry.Key) && nativeClockEmptyList(entry.Value)
	}
	if emptyDefault {
		var kept []*build.KeyValueExpr
		for _, entry := range dict.List {
			if !nativeClockIsOutsideLabel(entry.Key) || !nativeClockEmptyList(entry.Value) || nativeClockHasKeep(entry) ||
				slices.ContainsFunc(dict.List, func(other *build.KeyValueExpr) bool {
					return !nativeClockEmptyList(other.Value) && nativeClockSpecializes(entry, other)
				}) {
				kept = append(kept, entry)
			}
		}
		dict.List = kept
	}
	for _, entry := range dict.List {
		if !nativeClockEmptyList(entry.Value) || nativeClockHasKeep(entry) || !nativeClockIsDefaultKey(entry.Key) && !nativeClockIsOutsideLabel(entry.Key) {
			return expr
		}
	}
	if nativeClockHasKeep(expr) {
		return expr
	}
	return &build.ListExpr{}
}

func nativeClockStripStarlarkCommon(parsed *build.File) {
	stripComments := func(comments *build.Comments) {
		for _, group := range []*[]build.Comment{&comments.Before, &comments.Suffix, &comments.After} {
			*group = slices.DeleteFunc(*group, func(c build.Comment) bool {
				if nativeClockKeepComment.MatchString(c.Token) {
					return false
				}
				if strings.Contains(c.Token, "gazelle:") {
					match := nativeClockGazelleResolve.FindStringSubmatch(c.Token)
					return match != nil && nativeClockIsOutsideLabelValue(match[1])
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
}

func nativeClockClearLayoutFlags(parsed *build.File) {
	build.Walk(parsed, func(node build.Expr, _ []build.Expr) {
		switch node := node.(type) {
		case *build.ListExpr:
			node.ForceMultiLine = false
		case *build.DictExpr:
			node.ForceMultiLine = false
		case *build.CallExpr:
			node.ForceMultiLine = false
			node.ForceCompact = false
		case *build.TupleExpr:
			node.ForceMultiLine = false
			node.ForceCompact = false
		}
	})
}

func nativeClockStarlarkRemainder(parsed *build.File) []nativeClockRemainder {
	nativeClockClearLayoutFlags(parsed)
	var rest []nativeClockRemainder
	appendFileComments := func(comments []build.Comment) {
		for _, c := range comments {
			rest = append(rest, nativeClockRemainder{text: c.Token, line: c.Start.Line})
		}
	}
	appendFileComments(parsed.Comment().Before)
	appendFileComments(parsed.Comment().Suffix)
	for _, stmt := range parsed.Stmt {
		text := nativeClockFormatExpr(stmt)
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

func nativeClockStripModuleBazel(parsed *build.File) []nativeClockRemainder {
	nativeClockStripStarlarkCommon(parsed)
	parsed.Stmt = slices.DeleteFunc(parsed.Stmt, func(stmt build.Expr) bool {
		call, ok := stmt.(*build.CallExpr)
		return ok && !nativeClockHasKeep(call) && nativeClockIsOutsideModuleCall(call)
	})
	return nativeClockStarlarkRemainder(parsed)
}

func nativeClockStripBuild(parsed *build.File) []nativeClockRemainder {
	nativeClockStripStarlarkCommon(parsed)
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
	return nativeClockStarlarkRemainder(parsed)
}

func nativeClockFormatExpr(expr build.Expr) string {
	lines := strings.Split(build.FormatString(&build.File{Type: build.TypeBuild, Stmt: []build.Expr{expr}}), "\n")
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
		expr.List = slices.DeleteFunc(expr.List, drop)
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
	default:
		if dict, ok := nativeClockSelectDict(expr); ok {
			return nativeClockStripSelect(expr, dict, drop)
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
	default:
		if dict, ok := nativeClockSelectDict(expr); ok && !nativeClockHasKeep(expr) {
			for _, entry := range dict.List {
				if !nativeClockIsDefaultKey(entry.Key) && !nativeClockIsOutsideLabel(entry.Key) || !nativeClockOnlyOutsideLabels(entry.Value) {
					return false
				}
			}
			return true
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

type nativeClockMismatchKind uint8

const (
	nativeClockMismatchNone nativeClockMismatchKind = iota
	nativeClockMismatchRemoved
	nativeClockMismatchAdded
	nativeClockMismatchChanged
)

func nativeClockFirstMismatch[T any](before, after []T, text func(T) string) (nativeClockMismatchKind, int) {
	for i := range max(len(before), len(after)) {
		if i < len(before) && i < len(after) && text(before[i]) == text(after[i]) {
			continue
		}
		if i >= len(after) || i+1 < len(before) && text(before[i+1]) == text(after[i]) {
			return nativeClockMismatchRemoved, i
		}
		if i >= len(before) || i+1 < len(after) && text(before[i]) == text(after[i+1]) {
			return nativeClockMismatchAdded, i
		}
		return nativeClockMismatchChanged, i
	}
	return nativeClockMismatchNone, 0
}

func nativeClockChangedLineIn(expr build.Expr, changed []nativeClockChangedLine) (int, bool) {
	start, end := expr.Span()
	first := start.Line
	for _, c := range expr.Comment().Before {
		first = min(first, c.Start.Line)
	}
	for _, ch := range changed {
		if ch.line >= first && ch.line <= end.Line {
			return ch.line, true
		}
	}
	return start.Line, false
}

func nativeClockRemainderLine(item nativeClockRemainder, changed []nativeClockChangedLine) int {
	line, found := item.line, slices.ContainsFunc(changed, func(ch nativeClockChangedLine) bool { return ch.line == item.line })
	if item.expr != nil {
		line, found = nativeClockChangedLineIn(item.expr, changed)
	}
	if !found && len(changed) > 0 {
		return changed[0].line
	}
	return max(1, line)
}

func nativeClockCompareRemainder(file string, before, after []nativeClockRemainder, changed [2][]nativeClockChangedLine) string {
	kind, i := nativeClockFirstMismatch(before, after, func(item nativeClockRemainder) string { return item.text })
	switch kind {
	case nativeClockMismatchNone:
		return ""
	case nativeClockMismatchRemoved:
		line := nativeClockRemainderLine(before[i], changed[0])
		return fmt.Sprintf("%s:%d: changes more than a dependency change needs: removed %q", file, line, nativeClockFirstLine(before[i].text))
	case nativeClockMismatchAdded:
		line := nativeClockRemainderLine(after[i], changed[1])
		return fmt.Sprintf("%s:%d: changes more than a dependency change needs: added %q", file, line, nativeClockFirstLine(after[i].text))
	default:
		if before[i].expr != nil && after[i].expr != nil {
			line, found, detail := nativeClockFirstDiff(before[i].expr, after[i].expr, changed)
			if !found && len(changed[1]) > 0 {
				line = changed[1][0].line
			} else if !found && len(changed[0]) > 0 {
				line = changed[0][0].line
			}
			return fmt.Sprintf("%s:%d: changes more than a dependency change needs: %s", file, max(1, line), detail)
		}
		return fmt.Sprintf("%s:%d: changes more than a dependency change needs: %q became %q", file, nativeClockRemainderLine(after[i], changed[1]), nativeClockFirstLine(before[i].text), nativeClockFirstLine(after[i].text))
	}
}

func nativeClockFirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func nativeClockExprs[E build.Expr](items []E) []build.Expr {
	out := make([]build.Expr, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func nativeClockChildren(before, after build.Expr) [][2][]build.Expr {
	one := func(a, b build.Expr) [2][]build.Expr { return [2][]build.Expr{{a}, {b}} }
	switch a := before.(type) {
	case *build.LoadStmt:
		if b, ok := after.(*build.LoadStmt); ok {
			return [][2][]build.Expr{one(a.Module, b.Module), {nativeClockExprs(a.To), nativeClockExprs(b.To)}, {nativeClockExprs(a.From), nativeClockExprs(b.From)}}
		}
	case *build.CallExpr:
		if b, ok := after.(*build.CallExpr); ok {
			return [][2][]build.Expr{one(a.X, b.X), {a.List, b.List}}
		}
	case *build.AssignExpr:
		if b, ok := after.(*build.AssignExpr); ok && a.Op == b.Op {
			return [][2][]build.Expr{one(a.LHS, b.LHS), one(a.RHS, b.RHS)}
		}
	case *build.ListExpr:
		if b, ok := after.(*build.ListExpr); ok {
			return [][2][]build.Expr{{a.List, b.List}}
		}
	case *build.TupleExpr:
		if b, ok := after.(*build.TupleExpr); ok {
			return [][2][]build.Expr{{a.List, b.List}}
		}
	case *build.DictExpr:
		if b, ok := after.(*build.DictExpr); ok {
			return [][2][]build.Expr{{nativeClockExprs(a.List), nativeClockExprs(b.List)}}
		}
	case *build.KeyValueExpr:
		if b, ok := after.(*build.KeyValueExpr); ok {
			return [][2][]build.Expr{one(a.Key, b.Key), one(a.Value, b.Value)}
		}
	case *build.BinaryExpr:
		if b, ok := after.(*build.BinaryExpr); ok && a.Op == b.Op {
			return [][2][]build.Expr{one(a.X, b.X), one(a.Y, b.Y)}
		}
	case *build.DefStmt:
		if b, ok := after.(*build.DefStmt); ok && a.Name == b.Name {
			return [][2][]build.Expr{{a.Params, b.Params}, {a.Body, b.Body}}
		}
	case *build.IfStmt:
		if b, ok := after.(*build.IfStmt); ok {
			return [][2][]build.Expr{one(a.Cond, b.Cond), {a.True, b.True}, {a.False, b.False}}
		}
	case *build.ForStmt:
		if b, ok := after.(*build.ForStmt); ok {
			return [][2][]build.Expr{one(a.Vars, b.Vars), one(a.X, b.X), {a.Body, b.Body}}
		}
	}
	return nil
}

func nativeClockFirstDiff(before, after build.Expr, changed [2][]nativeClockChangedLine) (int, bool, string) {
	line, found, detail := nativeClockNodeDiff(before, after, changed)
	if found {
		return line, true, detail
	}
	for _, side := range []int{1, 0} {
		if changedLine, ok := nativeClockChangedLineIn([]build.Expr{before, after}[side], changed[side]); ok {
			i := slices.IndexFunc(changed[side], func(ch nativeClockChangedLine) bool { return ch.line == changedLine })
			return changedLine, true, fmt.Sprintf("%s %q", []string{"removed", "added"}[side], strings.TrimSpace(changed[side][i].text))
		}
	}
	return line, false, detail
}

func nativeClockNodeDiff(before, after build.Expr, changed [2][]nativeClockChangedLine) (int, bool, string) {
	for _, child := range nativeClockChildren(before, after) {
		kind, i := nativeClockFirstMismatch(child[0], child[1], nativeClockFormatExpr)
		switch kind {
		case nativeClockMismatchNone:
			continue
		case nativeClockMismatchRemoved:
			line, found := nativeClockChangedLineIn(child[0][i], changed[0])
			return line, found, fmt.Sprintf("removed %q", nativeClockFirstLine(nativeClockFormatExpr(child[0][i])))
		case nativeClockMismatchAdded:
			line, found := nativeClockChangedLineIn(child[1][i], changed[1])
			return line, found, fmt.Sprintf("added %q", nativeClockFirstLine(nativeClockFormatExpr(child[1][i])))
		default:
			return nativeClockFirstDiff(child[0][i], child[1][i], changed)
		}
	}
	if line, found, detail, ok := nativeClockFirstCommentDiff(before, after, changed); ok {
		return line, found, detail
	}
	start, _ := after.Span()
	return start.Line, false, fmt.Sprintf("%q became %q", nativeClockFirstLine(nativeClockFormatExpr(before)), nativeClockFirstLine(nativeClockFormatExpr(after)))
}

func nativeClockFirstCommentDiff(before, after build.Expr, changed [2][]nativeClockChangedLine) (int, bool, string, bool) {
	oldGroups, newGroups := nativeClockCommentGroups(before), nativeClockCommentGroups(after)
	for i := range min(len(oldGroups), len(newGroups)) {
		for _, pair := range [][2][]build.Comment{
			{oldGroups[i].Before, newGroups[i].Before},
			{oldGroups[i].Suffix, newGroups[i].Suffix},
			{oldGroups[i].After, newGroups[i].After},
		} {
			kind, idx := nativeClockFirstMismatch(pair[0], pair[1], func(c build.Comment) string { return c.Token })
			side, detail := 1, ""
			switch kind {
			case nativeClockMismatchNone:
				continue
			case nativeClockMismatchRemoved:
				side, detail = 0, fmt.Sprintf("removed %q", pair[0][idx].Token)
			case nativeClockMismatchAdded:
				detail = fmt.Sprintf("added %q", pair[1][idx].Token)
			default:
				detail = fmt.Sprintf("%q became %q", pair[0][idx].Token, pair[1][idx].Token)
			}
			line := pair[side][idx].Start.Line
			return line, slices.ContainsFunc(changed[side], func(ch nativeClockChangedLine) bool { return ch.line == line }), detail, true
		}
	}
	return 0, false, "", false
}
