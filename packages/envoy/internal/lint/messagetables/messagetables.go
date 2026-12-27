// Package messagetables holds the rule that the module's Go code reads and writes no message
// table and no column that names a message, but under the exemptions Exemptions names and in the
// readers Allowed lists. Every stored message is a comment with the same id, and the bridge's
// triggers alone carry an act between the two, so a Go statement that reads a message table reads
// what a comment already holds, and one that writes it writes past the comment.
//
// The rule reads every Go string of each non-test file of the packages that can send SQL to
// Dispatch's database (reachesTheDatabase), but those of a helper package of tests (a package whose
// name ends in test, such as storetest) and of the migrations, as package sqltext folds it, and
// refuses:
//
//   - a message table (Tables) after from, join, into, update, table, references or using, or
//     after a comma in a from list;
//   - a qualified column x.message_id or x.question_message, or messages.<column>;
//   - a bare message_id or question_message in a statement whose table after into, update, from
//     or join is one of ColumnTables;
//   - a string literal whose whole value is a message table's name, which a builder of SQL takes
//     as a table's name, but in the four shapes that name no table: the Resource of a route row,
//     the plural after its singular in a call that counts a noun, an operand of == or !=, and the
//     key of a log attribute that package log/slog takes.
//
// A route's path segment (/messages/{id}), a struct tag and a JSON key of a stored event or a
// recovery point ('message_id') name no table, and the rule matches none of them. NamesMessage is
// the rule's reading of a statement, which the tests that read the statements a server sends match
// them by too.
package messagetables

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each Go string of a non-test file that names a message table or a column that
// names a message outside Exemptions and Allowed, and each entry of Allowed that names none.
var Analyzer = newAnalyzer(Allowed)

// newAnalyzer is the rule over allowed, the readers it lets name a message table: the module's
// own (Allowed), or a test's.
func newAnalyzer(allowed []string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "messagetables",
		Doc:      "reports, in a non-test file of a package that can send SQL to Dispatch's database and is no helper of tests, a Go string whose SQL names a message table or a column that names a message (messagetables.Tables, messagetables.ColumnTables) outside messagetables.Exemptions and messagetables.Allowed, and an entry of messagetables.Allowed that names none",
		Requires: []*analysis.Analyzer{sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, allowed) },
	}
}

// Tables is every message table, each of which a stored message's comment twins.
var Tables = []string{
	"messages",
	"message_deliveries",
	"message_blocks",
	"message_block_state",
	"message_block_refs",
	"message_send_request_keys",
	"user_agent_thread_dismissed",
}

// ColumnTables is every table that holds a column naming a message beside the rows of other
// posts, whose message_id or question_message a statement on the table names bare.
var ColumnTables = []string{
	"post_body_history",
	"going_request_posts",
	"ask_rewrites",
	"outbox_role_undelivered_notes",
	"user_agent_thread_dismissed",
	"item_person_mentions",
}

// Exemption is a place of the module that may name a message table: Holder, the function (by the
// name sqltext gives it, "Recv.Name" for a method) or package-level value, of the package in the
// directory Package, within packages/envoy, in its file named File where File is set and in any of
// its files otherwise; with the reason.
type Exemption struct {
	Package, File, Holder, Reason string
}

// movedPostsCopyReason is the reason of each exemption of the copy of the moved posts, each of its
// file alone, so a holder of the same name in another file of store, an init among them, is judged.
const movedPostsCopyReason = "it makes the comment of each message until the message tables are deleted"

// baseSendersReason is the reason of each exemption of the frozen copy of the base's predicates, which
// no server runs.
const baseSendersReason = "a frozen copy of what the pinned base's senders read, which the tests of this release run"

// Exemptions is every place that may name a message table for as long as the message tables
// exist. No entry is reported for naming none: an exemption outlasts any one reader.
var Exemptions = []Exemption{
	{Package: "internal/dispatch/store", File: "moved_posts_copy.go", Holder: "movedPostsCopySteps", Reason: movedPostsCopyReason},
	{Package: "internal/dispatch/store", File: "moved_posts_copy.go", Holder: "MarkMovedPostsCopyDone", Reason: movedPostsCopyReason},
	{Package: "internal/dispatch/asof", Holder: "shadows", Reason: "the list of the tables a past-time read shadows names each table the database holds while it holds it"},
	{Package: "internal/dispatch/asof", Holder: "CutReadTables", Reason: "the list of the tables a past-time read reads under a predicate names each table the database holds while it holds it"},
	{Package: "internal/dispatch/releaseonepin", File: "base_senders.go", Holder: "LaterReleasePostSQL", Reason: baseSendersReason},
	{Package: "internal/dispatch/releaseonepin", File: "base_senders.go", Holder: "LaterReleaseMessageAttemptSQL", Reason: baseSendersReason},
	{Package: "internal/dispatch/releaseonepin", File: "guard_skips.go", Holder: "GuardSkips", Reason: baseSendersReason},
}

// Allowed is every reader of a message table that the base release this one stands on holds and
// this release has not moved to comments yet, by its file within packages/envoy, ": " and the
// function that holds the statement as package sqltext names it ("Recv.Name" for a method) or,
// outside any function, the package-level value. Each is removed, or moved to comments, by the
// change that owns its reader, and the list is empty once every one is.
var Allowed = []string{}

// tablesPattern is the alternation of a list of tables as a statement names one (sqltext's
// TablePattern), the table its first group.
func tablesPattern(tables []string) string {
	patterns := make([]string, len(tables))
	for index, table := range tables {
		patterns[index] = sqltext.TablePattern(table)
	}
	return `(` + strings.Join(patterns, "|") + `)`
}

// The words of each pattern are apart by \s or \s?, which on a folded statement, whose whitespace
// is one space, read that space.
var (
	// tableAfterKeyword is a message table after a keyword that names a table.
	tableAfterKeyword = regexp.MustCompile(`\b(?:from|join|into|update|table|references|using)\s(?:only\s)?` + tablesPattern(Tables))
	// tableInFromList is a message table after a comma of a from list: each entry before it a name,
	// qualified or not, with or without an alias.
	tableInFromList = regexp.MustCompile(`\bfrom\s(?:"?\w+"?(?:\."?\w+"?)?(?:\s(?:as\s)?\w+)?\s?,\s?)+` + tablesPattern(Tables))
	// qualifiedColumn is a column that names a message, qualified by its table or an alias.
	qualifiedColumn = regexp.MustCompile(`\b\w+\.(?:message_id|question_message)\b`)
	// messagesColumn is a column of the messages table qualified by its name, not a word of a
	// path or a dotted name, such as api/messages.go.
	messagesColumn = regexp.MustCompile(`(?:^|[^\w/.])"?messages"?\.\w+`)
	// columnTable is a table of ColumnTables after a keyword that names the table a statement
	// writes or reads.
	columnTable = regexp.MustCompile(`\b(?:into|update|from|join)\s(?:only\s)?` + tablesPattern(ColumnTables))
	// bareColumn is a column that names a message neither qualified nor quoted as a JSON key.
	bareColumn = regexp.MustCompile(`(?:^|[^\w'".])(message_id|question_message)(?:$|[^\w'"])`)
)

// NamesMessage is the first place where statement, lower-cased with its whitespace collapsed,
// names a message table or a column that names a message, and false where it names none.
func NamesMessage(statement string) (string, bool) {
	for _, pattern := range []*regexp.Regexp{tableAfterKeyword, tableInFromList, qualifiedColumn, messagesColumn} {
		if match := pattern.FindString(statement); match != "" {
			return strings.TrimSpace(match), true
		}
	}
	if columnTable.MatchString(statement) {
		if match := bareColumn.FindStringSubmatch(statement); match != nil {
			return match[1], true
		}
	}
	return "", false
}

// readComments is what a refused statement does instead.
const readComments = "every stored message is a comment with the same id, and the bridge's triggers alone carry an act between the two: " +
	"read and write the comment side, or, for a reader of the base release that its own change has not moved yet, name it in messagetables.Allowed"

// reachesTheDatabase is whether pkg, a package of the module, can send SQL to Dispatch's database: it is
// one of Dispatch's own, or it imports one, or it imports a Postgres driver.
func reachesTheDatabase(pkg *types.Package) bool {
	return ofDispatch(pkg.Path()) || report.InModule(pkg.Path()) && slices.ContainsFunc(pkg.Imports(), func(imported *types.Package) bool {
		return ofDispatch(imported.Path()) || imported.Path() == "database/sql" || strings.HasPrefix(imported.Path(), "github.com/jackc/pgx/")
	})
}

// ofDispatch is whether the package at path is one of the Dispatch server's or of its commands.
func ofDispatch(path string) bool {
	return strings.HasPrefix(path, report.ModulePath+"/internal/dispatch/") || strings.HasPrefix(path, report.ModulePath+"/cmd/dispatch")
}

func run(pass *analysis.Pass, allowed []string) error {
	if !reachesTheDatabase(pass.Pkg) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	seen := map[string]bool{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok || strings.HasPrefix(site.Path, "internal/dispatch/store/migrations/") {
			continue
		}
		files[site.Path] = file.Syntax
		directory = path.Dir(site.Path)
		judge := func(pos token.Pos, holder, format string, args ...any) {
			if exempt(site.Path, holder) {
				return
			}
			where := holderPlace(site.Path, holder)
			if slices.Contains(allowed, where) {
				seen[where] = true
				return
			}
			report.Reportf(pass, pos, "%s %s. %s", where, fmt.Sprintf(format, args...), readComments)
		}
		named := namesNoTable(pass.TypesInfo, file.Syntax)
		for _, statement := range file.Statements() {
			if declares(pass, statement.Expr) {
				continue
			}
			if match, ok := NamesMessage(statement.Text); ok {
				judge(statement.Expr.Pos(), cmp.Or(statement.Function, statement.Value), "names a message table or a column that names a message, %q, in %q", match, statement.Text)
			}
		}
		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING || named[literal] {
				return true
			}
			if value, err := strconv.Unquote(literal.Value); err == nil && slices.Contains(Tables, value) {
				judge(literal.Pos(), holderOf(file.Syntax, literal.Pos()), "names the message table %q as a string, which a builder of SQL takes as a table's name", value)
			}
			return true
		})
	}
	if directory == "" {
		return nil
	}
	for _, where := range allowed {
		file, holder, _ := strings.Cut(where, ": ")
		if path.Dir(file) != directory || seen[where] {
			continue
		}
		function := holder
		if dot := strings.LastIndex(holder, "."); dot >= 0 {
			function = holder[dot+1:]
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function),
			"%s is an entry of messagetables.Allowed, and the rule no longer sees it name a message table or a column that names a message: take it off the list", where)
	}
	return nil
}

// holderPlace is the entry of Allowed that names holder in the file at path: "<path>: <holder>",
// or the path alone for a string outside any function and value.
func holderPlace(path, holder string) string {
	if holder == "" {
		return path
	}
	return path + ": " + holder
}

// exempt is whether an exemption covers holder in the file at file, a path within packages/envoy.
func exempt(file, holder string) bool {
	return slices.ContainsFunc(Exemptions, func(exemption Exemption) bool {
		return exemption.Package == path.Dir(file) && (exemption.File == "" || exemption.File == path.Base(file)) &&
			exemption.Holder == holder
	})
}

// declares is whether expression is the name a package-level declaration declares, which the
// fold reads as its value's text: the value is judged where it is written, once.
func declares(pass *analysis.Pass, expression ast.Expr) bool {
	name, ok := expression.(*ast.Ident)
	return ok && pass.TypesInfo.Defs[name] != nil
}

// namesNoTable is each string literal of file whose whole value would name a message table and
// that names none: a struct tag, an import path, the Resource of a route row, the plural after its
// singular in a call that counts a noun (a count that is no string, then the singular, then the
// plural, as quantity(n, "message", "messages")), an operand of == or !=, and the key of a log
// attribute (logKeys, and the Key of a slog.Attr literal).
func namesNoTable(info *types.Info, file *ast.File) map[*ast.BasicLit]bool {
	named := map[*ast.BasicLit]bool{}
	literal := func(expression ast.Expr) (*ast.BasicLit, string) {
		basic, ok := expression.(*ast.BasicLit)
		if !ok || basic.Kind != token.STRING {
			return nil, ""
		}
		value, err := strconv.Unquote(basic.Value)
		if err != nil {
			return nil, ""
		}
		return basic, value
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Field:
			if node.Tag != nil {
				named[node.Tag] = true
			}
		case *ast.ImportSpec:
			named[node.Path] = true
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok && key.Name == "Resource" {
				if basic, _ := literal(node.Value); basic != nil {
					named[basic] = true
				}
			}
		case *ast.CompositeLit:
			if isSlogAttr(info.TypeOf(node)) {
				for _, element := range node.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Key" {
							if basic, _ := literal(pair.Value); basic != nil {
								named[basic] = true
							}
						}
					}
				}
			}
		case *ast.CallExpr:
			for _, key := range logKeys(info, node) {
				if basic, _ := literal(key); basic != nil {
					named[basic] = true
				}
			}
			for index := 2; index < len(node.Args); index++ {
				count, _ := literal(node.Args[index-2])
				_, singular := literal(node.Args[index-1])
				plural, value := literal(node.Args[index])
				if count == nil && plural != nil && singular != "" && value == singular+"s" {
					named[plural] = true
				}
			}
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				for _, operand := range []ast.Expr{node.X, node.Y} {
					if basic, _ := literal(operand); basic != nil {
						named[basic] = true
					}
				}
			}
		}
		return true
	})
	return named
}

// logKeys is each argument of call that a function or method of package log/slog takes as the key
// of a log attribute: the first argument of a constructor of an attribute (a first parameter named
// key, as slog.Int(key, value) and slog.Group(key, args...)), and each string of the key-value
// pairs of a variadic ...any, read as slog reads them, where a string is a key and the argument
// after it its value, and an Attr stands alone.
func logKeys(info *types.Info, call *ast.CallExpr) []ast.Expr {
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	default:
		return nil
	}
	function, ok := info.Uses[name].(*types.Func)
	if !ok || function.Pkg() == nil || function.Pkg().Path() != "log/slog" {
		return nil
	}
	signature := function.Signature()
	parameters := signature.Params()
	var keys []ast.Expr
	if parameters.Len() > 0 && parameters.At(0).Name() == "key" && len(call.Args) > 0 {
		keys = append(keys, call.Args[0])
	}
	if !signature.Variadic() || call.Ellipsis.IsValid() {
		return keys
	}
	pairs := parameters.Len() - 1
	if element, ok := parameters.At(pairs).Type().(*types.Slice).Elem().Underlying().(*types.Interface); !ok || !element.Empty() {
		return keys
	}
	for index := pairs; index+1 < len(call.Args); index++ {
		if types.Identical(types.Default(info.TypeOf(call.Args[index])), types.Typ[types.String]) {
			keys = append(keys, call.Args[index])
			index++
		}
	}
	return keys
}

// isSlogAttr is whether t is log/slog's Attr.
func isSlogAttr(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "log/slog" && named.Obj().Name() == "Attr"
}

// holderOf is the function or package-level value of file that holds pos, as package sqltext
// names a statement's: "F" or "Recv.Name" for a function, the name of a value, the names of a
// declaration of several comma-joined where its values are not one per name, and none elsewhere.
func holderOf(file *ast.File, pos token.Pos) string {
	for _, declared := range file.Decls {
		if pos < declared.Pos() || pos >= declared.End() {
			continue
		}
		switch declared := declared.(type) {
		case *ast.FuncDecl:
			return astread.FuncName(declared)
		case *ast.GenDecl:
			for _, spec := range declared.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok || pos < spec.Pos() || pos >= spec.End() {
					continue
				}
				names := make([]string, len(values.Names))
				for index, name := range values.Names {
					names[index] = name.Name
				}
				if len(values.Values) == len(values.Names) {
					for index, value := range values.Values {
						if pos >= value.Pos() && pos < value.End() {
							return names[index]
						}
					}
				}
				return strings.Join(names, ", ")
			}
		}
	}
	return ""
}
