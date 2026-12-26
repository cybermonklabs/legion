package contractsource

import (
	"fmt"
	"go/token"
	"slices"
	"strings"
	"unicode/utf8"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type fragmentKind uint8

const (
	fragmentText fragmentKind = iota
	fragmentIdentifier
	fragmentScalar
)

type sqlFragment struct {
	kind  fragmentKind
	text  string
	value ssa.Value
}

type fragmentQuery struct {
	tree        *pg.ParseResult
	identifiers map[string]ssa.Value
}

func (a *analyzer) fragments(value ssa.Value, target ssa.CallInstruction, seen map[ssa.Value]bool) ([]sqlFragment, error) {
	if value == nil || seen[value] || len(seen) >= 64 {
		return nil, fmt.Errorf("SQL fragment has unresolved or recursive input")
	}
	seen[value] = true
	defer delete(seen, value)
	if text, known := constantSQL(value); known {
		return []sqlFragment{{text: text}}, nil
	}
	if binary, ok := value.(*ssa.BinOp); ok && binary.Op == token.ADD {
		left, err := a.fragments(binary.X, target, seen)
		if err != nil {
			return nil, err
		}
		right, err := a.fragments(binary.Y, target, seen)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	if call, ok := value.(*ssa.Call); ok {
		if id, known := driverCallee(call.Common()); known && id.Package == driverPath && id.Name == "Sanitize" && strings.HasSuffix(id.Receiver, ".Identifier") {
			return []sqlFragment{{kind: fragmentIdentifier, value: call}}, nil
		}
	}
	if load, ok := value.(*ssa.UnOp); ok && load.Op == token.MUL && a.scannedLiteral(load.X, target) {
		return []sqlFragment{{kind: fragmentScalar, value: load.X}}, nil
	}
	if sources, known := a.flow.sources(value); known && len(sources) == 1 {
		return a.fragments(sources[0], target, seen)
	}
	return nil, fmt.Errorf("SQL fragment input is unresolved: %s", value.Name())
}

func (a *analyzer) parseFragments(value ssa.Value, target ssa.CallInstruction) (fragmentQuery, error) {
	parts, err := a.fragments(value, target, map[ssa.Value]bool{})
	if err != nil {
		return fragmentQuery{}, err
	}
	prefix := "contract_fragment_"
	for {
		collision := false
		for _, part := range parts {
			collision = collision || strings.Contains(part.text, prefix)
		}
		if !collision {
			break
		}
		prefix += "x"
	}
	query := fragmentQuery{identifiers: map[string]ssa.Value{}}
	var holes []fragmentToken
	var text strings.Builder
	for index, part := range parts {
		if part.kind == fragmentText {
			text.WriteString(part.text)
			continue
		}
		if !fragmentBoundary(parts, index) {
			return query, fmt.Errorf("SQL hole splits a token, quote or comment")
		}
		name := fmt.Sprintf("%s%d", prefix, index)
		start := text.Len()
		kind := pg.Token_SCONST
		if part.kind == fragmentIdentifier {
			text.WriteString(`"` + name + `"`)
			query.identifiers[name] = part.value
			kind = pg.Token_IDENT
		} else {
			text.WriteString("'" + name + "'")
		}
		holes = append(holes, fragmentToken{start: start, end: text.Len(), kind: kind})
	}
	scanned, err := pgquery.Scan(text.String())
	if err != nil {
		return query, fmt.Errorf("SQL fragment tokens are incomplete: %w", err)
	}
	for _, hole := range holes {
		found := false
		for _, token := range scanned.Tokens {
			if int(token.Start) == hole.start && int(token.End) == hole.end && token.Token == hole.kind {
				found = true
				break
			}
		}
		if !found {
			return query, fmt.Errorf("SQL hole splits a token, quote or comment")
		}
	}
	query.tree, err = pgquery.Parse(text.String())
	if err != nil {
		return query, fmt.Errorf("SQL fragment context is incomplete: %w", err)
	}
	return query, nil
}

type fragmentToken struct {
	start, end int
	kind       pg.Token
}

func fragmentBoundary(parts []sqlFragment, index int) bool {
	word := func(value rune) bool {
		return value >= utf8.RuneSelf || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' ||
			value >= '0' && value <= '9' || strings.ContainsRune("_'\"$-/*", value)
	}
	if index > 0 && parts[index-1].kind == fragmentText && parts[index-1].text != "" {
		last, _ := utf8.DecodeLastRuneInString(parts[index-1].text)
		if word(last) {
			return false
		}
	}
	if index+1 < len(parts) && parts[index+1].kind == fragmentText && parts[index+1].text != "" {
		first, _ := utf8.DecodeRuneInString(parts[index+1].text)
		if word(first) {
			return false
		}
	}
	return true
}

func (a *analyzer) scannedLiteral(address ssa.Value, target ssa.CallInstruction) bool {
	allocated, local := address.(*ssa.Alloc)
	if target == nil || a.boundary != "" || !local || allocated.Parent() != target.Parent() {
		return false
	}
	for _, instruction := range a.flow.calls {
		call, ok := instruction.(*ssa.Call)
		if !ok || call.Parent() != target.Parent() || !checkedSuccess(call, target) {
			continue
		}
		common := call.Common()
		if !common.IsInvoke() || common.Method.Name() != "Scan" || common.Method.Pkg() == nil || common.Method.Pkg().Path() != driverPath || len(common.Args) != 1 {
			continue
		}
		args, known := a.flow.elements(common.Args[0], call)
		if !known || len(args) != 1 {
			continue
		}
		boxed, ok := args[0].(*ssa.MakeInterface)
		if !ok || boxed.X != address || !scanAddressOnly(address, boxed, call) {
			continue
		}
		if !a.driverReceiver(common.Value, "Scan", map[ssa.Value]bool{}) {
			continue
		}
		row, ok := common.Value.(*ssa.Call)
		if !ok {
			continue
		}
		executions := a.executions(row)
		if len(executions) != 1 {
			continue
		}
		execution := executions[0]
		if execution.object.Name() != "QueryRow" || execution.object.Pkg() == nil || execution.object.Pkg().Path() != driverPath ||
			!a.unrewritten(execution) || !a.driverReceiver(execution.receiver, "QueryRow", map[ssa.Value]bool{}) {
			continue
		}
		texts, known := a.flow.texts(execution.args[execution.argument.Index], map[ssa.Value]bool{})
		if !known || len(texts) != 1 {
			continue
		}
		parsed, err := pgquery.Parse(texts[0])
		if err != nil || len(parsed.Stmts) != 1 {
			continue
		}
		selectSQL := parsed.Stmts[0].Stmt.GetSelectStmt()
		if selectSQL == nil || len(selectSQL.FromClause) != 0 || selectSQL.WhereClause != nil || selectSQL.WithClause != nil || len(selectSQL.TargetList) != 1 {
			continue
		}
		function := selectSQL.TargetList[0].GetResTarget().GetVal().GetFuncCall()
		if function == nil {
			continue
		}
		name, named := sqltree.CallName(function)
		if named && name.Name == "quote_literal" && (name.Schema == "" || name.Schema == "pg_catalog") && len(function.Args) == 1 {
			return true
		}
	}
	return false
}

func scanAddressOnly(address ssa.Value, boxed *ssa.MakeInterface, call *ssa.Call) bool {
	arguments, ok := call.Common().Args[0].(*ssa.Slice)
	if !ok {
		return false
	}
	array, ok := arguments.X.(*ssa.Alloc)
	if !ok || array.Parent() != call.Parent() || !referencesOnly(arguments, call) {
		return false
	}
	boxedRefs := boxed.Referrers()
	if boxedRefs == nil {
		return false
	}
	var write *ssa.Store
	for _, ref := range *boxedRefs {
		if _, debug := ref.(*ssa.DebugRef); debug {
			continue
		}
		stored, ok := ref.(*ssa.Store)
		if !ok || stored.Val != boxed || write != nil {
			return false
		}
		write = stored
	}
	if write == nil || !instructionBefore(write, call) {
		return false
	}
	index, ok := write.Addr.(*ssa.IndexAddr)
	if !ok || index.X != array || !referencesOnly(index, write) || !referencesOnly(array, index, arguments) {
		return false
	}
	if refs := address.Referrers(); refs != nil {
		for _, ref := range *refs {
			if ref == boxed {
				continue
			}
			switch ref := ref.(type) {
			case *ssa.DebugRef:
			case *ssa.UnOp:
				if ref.Op != token.MUL || ref.X != address {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func referencesOnly(value ssa.Value, allowed ...ssa.Instruction) bool {
	refs := value.Referrers()
	if refs == nil {
		return false
	}
	for _, ref := range *refs {
		if _, debug := ref.(*ssa.DebugRef); debug {
			continue
		}
		found := false
		for _, candidate := range allowed {
			found = found || ref == candidate
		}
		if !found {
			return false
		}
	}
	return true
}

// statementsParse reports whether PostgreSQL reads each text that is not a prepared name. A text
// with an absent part does not, and the grammar of its parts still holds what the others can be.
func (a *analyzer) statementsParse(texts []string) bool {
	return !slices.ContainsFunc(texts, func(text string) bool { return sqlText(text) && !a.parses(text) })
}

// parses reads each distinct text once, because many executions share a statement.
func (a *analyzer) parses(text string) bool {
	parsed, known := a.parsed[text]
	if !known {
		_, err := pgquery.Parse(text)
		parsed = err == nil
		if a.parsed == nil {
			a.parsed = map[string]bool{}
		}
		a.parsed[text] = parsed
	}
	return parsed
}

// runnable lists the statements of a composition that holds few texts. It leaves out a text that
// PostgreSQL does not parse, because no such statement runs, and answers none for a text that can
// be the name of a prepared statement.
func (a *analyzer) runnable(composed Composition) []string {
	texts, few := composed.texts()
	if !few || slices.ContainsFunc(texts, func(text string) bool { return !sqlText(text) }) {
		return nil
	}
	return slices.DeleteFunc(texts, func(text string) bool { return !a.parses(text) })
}

// composedText records SQL that is not a finite set of statements: its exact dependencies where its
// parts are one parsed statement, else the grammar of each separate text that can reach it.
func (a *analyzer) composedText(site *Site, value ssa.Value, target ssa.CallInstruction, execution executionCall) {
	dependencies, unknown := a.fragmentDependencies(value, target, execution)
	if len(unknown) == 0 {
		site.Dependencies = append(site.Dependencies, dependencies...)
		return
	}
	roots, unread := a.textFlow().statements(value)
	for _, root := range roots {
		if texts, known := a.flow.texts(root.value, map[ssa.Value]bool{}); known && a.statementsParse(texts) && !slices.ContainsFunc(texts, func(text string) bool { return !sqlText(text) }) {
			site.Statements = append(site.Statements, texts...)
			continue
		}
		composed, reasons := a.text.composition(root)
		if len(reasons) != 0 {
			unread = append(unread, reasons...)
		} else if len(composed) == 0 {
			continue
		} else if texts := a.runnable(composed); len(texts) != 0 {
			site.Statements = append(site.Statements, texts...)
		} else {
			site.Composed = append(site.Composed, Composed{At: a.place(valuePlaces(root.value)), Text: composed})
		}
	}
	if len(unread) != 0 {
		site.Unknown = append(site.Unknown, append(unread, unknown...)...)
	}
}

func (a *analyzer) fragmentDependencies(value ssa.Value, target ssa.CallInstruction, execution executionCall) ([]Dependency, []string) {
	query, err := a.parseFragments(value, target)
	if err != nil {
		return nil, []string{err.Error()}
	}
	var dependencies []Dependency
	seenIdentifiers := map[string]bool{}
	for _, statement := range query.tree.Stmts {
		err := sqltree.Walk(statement.Stmt.ProtoReflect(), func(node protoreflect.Message) error {
			switch n := node.Interface().(type) {
			case *pg.RangeVar:
				identifier, dynamic := query.identifiers[n.Relname]
				if dynamic {
					seenIdentifiers[n.Relname] = true
					if !a.freshIdentifier(identifier, target, execution) {
						return fmt.Errorf("SQL relation identifier has no checked same-transaction creation")
					}
				}
			case *pg.Constraint:
				if _, dynamic := query.identifiers[n.Conname]; dynamic {
					seenIdentifiers[n.Conname] = true
				}
			}
			return nil
		})
		if err != nil {
			return dependencies, []string{err.Error()}
		}
		uses, err := sqltree.RelationUses(statement.Stmt.ProtoReflect())
		if err != nil {
			return dependencies, []string{err.Error()}
		}
		for _, use := range uses {
			if _, dynamic := query.identifiers[use.Table]; !dynamic {
				dependencies = append(dependencies, Dependency{Table: use.Table, Columns: use.Columns, AllColumns: use.AllColumns})
			}
		}
	}
	for name := range query.identifiers {
		if !seenIdentifiers[name] {
			return dependencies, []string{"SQL identifier hole has unresolved syntax"}
		}
	}
	return dependencies, nil
}
