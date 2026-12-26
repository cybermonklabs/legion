package contractsource

import (
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type builderSQLUnitKind uint8

const (
	builderSQLExpression builderSQLUnitKind = iota
	builderSQLQuery
	builderSQLWith
	builderSQLDefinitions
	builderSQLPredicate
	builderSQLUnion
	builderSQLLiterals
	builderSQLJoin
	builderSQLPredicateHead
)

type builderSQLUnit struct {
	name              string
	kind              builderSQLUnitKind
	arms              []string
	leading, trailing bool
	scalarLiteral     bool
}

type builderSQLComposer struct {
	prefix                    string
	units                     map[string]*builderSQLUnit
	identities                map[string]int
	scopes                    [][]string
	ctes                      map[string]bool
	candidates                map[string]bool
	literals                  map[*builderSQLUnit][]*pg.Node
	nodes, bytes, work, depth int
}

type builderSQLCTEs struct {
	must map[string]bool
	may  map[string]bool
}

func (a *analyzer) builderDependencies(value ssa.Value, target ssa.CallInstruction) ([]Dependency, []string) {
	fragment, unknown := a.builderFragments(value, target)
	if len(unknown) != 0 {
		return nil, unknown
	}
	query, err := builderSQL(fragment, nil)
	if err != nil {
		return nil, []string{err.Error()}
	}
	dependencies := map[string]Dependency{}
	for _, statement := range query.Stmts {
		uses, err := sqltree.RelationUses(statement.Stmt.ProtoReflect())
		if err != nil {
			return nil, []string{err.Error()}
		}
		for _, use := range uses {
			prior := dependencies[use.Table]
			prior.Table, prior.AllColumns = use.Table, prior.AllColumns || use.AllColumns
			prior.Columns = sortedUnique(append(prior.Columns, use.Columns...))
			dependencies[use.Table] = prior
		}
	}
	var result []Dependency
	for _, dependency := range dependencies {
		if dependency.AllColumns {
			dependency.Columns = nil
		}
		result = append(result, dependency)
	}
	slices.SortFunc(result, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
	return result, nil
}

func builderSQL(fragment BuilderFragment, selection map[string]int) (*pg.ParseResult, error) {
	if len(selection) != 0 {
		return nil, fmt.Errorf("SQL fragment selections cannot replace alternative dependency analysis")
	}
	composer := &builderSQLComposer{prefix: "contract_builder_", units: map[string]*builderSQLUnit{}, identities: map[string]int{}, ctes: map[string]bool{}, candidates: map[string]bool{}, literals: map[*builderSQLUnit][]*pg.Node{}}
	var inspect func(BuilderFragment, int) error
	inspect = func(part BuilderFragment, depth int) error {
		composer.nodes++
		composer.bytes += len(part.Text)
		if depth > 128 || composer.nodes > builderNodeLimit || composer.bytes > builderWorkBytesLimit {
			return fmt.Errorf("SQL fragment composition size bound exceeded")
		}
		if len(part.Unknown) != 0 {
			return fmt.Errorf("SQL fragment is unresolved: %s", strings.Join(part.Unknown, "; "))
		}
		if part.Kind == builderChoice {
			if part.Identity == "" || len(part.Parts) < 2 {
				return fmt.Errorf("SQL fragment choice has no correlated identity or alternatives")
			}
			if count, exists := composer.identities[part.Identity]; exists && count != len(part.Parts) {
				return fmt.Errorf("SQL fragment choice has inconsistent alternatives")
			}
			composer.identities[part.Identity] = len(part.Parts)
		}
		for _, child := range part.Parts {
			if err := inspect(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := inspect(fragment, 0); err != nil {
		return nil, err
	}
	var collision func(BuilderFragment) bool
	collision = func(part BuilderFragment) bool {
		if strings.Contains(part.Text, composer.prefix) {
			return true
		}
		for _, child := range part.Parts {
			if collision(child) {
				return true
			}
		}
		return false
	}
	for collision(fragment) {
		composer.prefix += "x"
	}
	text, err := composer.render(fragment)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("SQL fragment is empty or a prepared name without session provenance")
	}
	parsed, err := composer.parse(text)
	if err != nil {
		return nil, err
	}
	for name := range composer.candidates {
		if composer.ctes[name] {
			return nil, fmt.Errorf("SQL fragment alternative relation can bind a CTE instead of a base relation")
		}
	}
	for _, statement := range parsed.Stmts {
		if err := sqltree.Walk(statement.Stmt.ProtoReflect(), func(node protoreflect.Message) error {
			switch node.Interface().(type) {
			case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
				return fmt.Errorf("SQL fragment has unresolved indirect execution")
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return parsed, nil
}

func (c *builderSQLComposer) render(fragment BuilderFragment) (string, error) {
	switch fragment.Kind {
	case builderText:
		if len(fragment.Text) > builderTextLimit {
			return "", fmt.Errorf("SQL fragment text bound exceeded")
		}
		return fragment.Text, nil
	case builderConcat:
		var text strings.Builder
		for _, child := range fragment.Parts {
			part, err := c.render(child)
			if err != nil {
				return "", err
			}
			if len(part) > builderTextLimit-text.Len() {
				return "", fmt.Errorf("SQL fragment text bound exceeded")
			}
			text.WriteString(part)
		}
		return text.String(), nil
	case builderChoice:
		unit := &builderSQLUnit{name: fmt.Sprintf("%s%d", c.prefix, len(c.units))}
		c.units[unit.name] = unit
		for _, child := range fragment.Parts {
			arm, err := c.render(child)
			if err != nil {
				return "", err
			}
			if _, err := checkChoiceArmLexical(arm); err != nil {
				return "", err
			}
			unit.arms = append(unit.arms, arm)
		}
		c.work += len(unit.arms) + len(unit.name)
		for _, arm := range unit.arms {
			c.work += len(arm)
		}
		if c.work > builderWorkBytesLimit {
			return "", fmt.Errorf("SQL fragment contextual work bound exceeded")
		}
		if err := c.classify(unit); err != nil {
			return "", err
		}
		return unit.placeholder(), nil
	default:
		return "", fmt.Errorf("SQL fragment contains an unresolved or unsupported typed hole")
	}
}

func builderSQLTokens(text string) ([]*pg.ScanToken, error) {
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return nil, fmt.Errorf("SQL fragment lexical context is incomplete: %w", err)
	}
	return scanned.Tokens, nil
}

func builderSQLSignificant(tokens []*pg.ScanToken) []*pg.ScanToken {
	var result []*pg.ScanToken
	for _, token := range tokens {
		if token.Token != pg.Token_SQL_COMMENT && token.Token != pg.Token_C_COMMENT {
			result = append(result, token)
		}
	}
	return result
}

func (c *builderSQLComposer) classify(unit *builderSQLUnit) error {
	found := false
	unit.scalarLiteral = true
	for _, arm := range unit.arms {
		tokens, err := builderSQLTokens(arm)
		if err != nil {
			return err
		}
		tokens = builderSQLSignificant(tokens)
		if len(tokens) != 1 || tokens[0].Token != pg.Token_SCONST && !c.units[arm[tokens[0].Start:tokens[0].End]].scalar() {
			unit.scalarLiteral = false
		}
		if len(tokens) == 0 {
			continue
		}
		kind := builderSQLExpression
		leading, trailing := tokens[0].Token == pg.Token(','), tokens[len(tokens)-1].Token == pg.Token(',')
		switch tokens[0].Token {
		case pg.Token_WITH:
			kind = builderSQLWith
			if parsed, err := pgquery.Parse(arm); err == nil && len(parsed.Stmts) == 1 && parsed.Stmts[0].Stmt.GetSelectStmt() != nil {
				kind = builderSQLQuery
			}
		case pg.Token_SELECT:
			kind = builderSQLQuery
		case pg.Token_AND, pg.Token_OR:
			kind = builderSQLPredicate
		case pg.Token_UNION:
			kind = builderSQLUnion
		case pg.Token_JOIN, pg.Token_LEFT, pg.Token_RIGHT, pg.Token_FULL, pg.Token_INNER_P, pg.Token_CROSS:
			kind = builderSQLJoin
		default:
			if c.literalTokens(arm, tokens) {
				kind = builderSQLLiterals
				break
			}
			index := 0
			for index < len(tokens) && tokens[index].Token == pg.Token('(') {
				index++
			}
			if index < len(tokens) && (tokens[index].Token == pg.Token_SELECT || tokens[index].Token == pg.Token_WITH) {
				kind = builderSQLQuery
			} else {
				index = 0
				if leading {
					index++
				}
				if index < len(tokens) && tokens[index].Token == pg.Token_IDENT {
					index++
					if index < len(tokens) && tokens[index].Token == pg.Token('(') {
						depth := 0
						for ; index < len(tokens); index++ {
							if tokens[index].Token == pg.Token('(') {
								depth++
							}
							if tokens[index].Token == pg.Token(')') {
								depth--
								if depth == 0 {
									index++
									break
								}
							}
						}
					}
					if index < len(tokens) && tokens[index].Token == pg.Token_AS {
						index++
						if index < len(tokens) && tokens[index].Token == pg.Token_NOT {
							index++
						}
						if index < len(tokens) && tokens[index].Token == pg.Token_MATERIALIZED {
							index++
						}
						if index < len(tokens) && tokens[index].Token == pg.Token('(') {
							kind = builderSQLDefinitions
						}
					}
				}
			}
		}
		if kind == builderSQLExpression && (tokens[len(tokens)-1].Token == pg.Token_AND || tokens[len(tokens)-1].Token == pg.Token_OR) {
			kind = builderSQLPredicateHead
		}
		if found && !leading && !trailing && !unit.leading && !unit.trailing && (unit.kind == builderSQLExpression && kind == builderSQLLiterals || unit.kind == builderSQLLiterals && kind == builderSQLExpression) {
			unit.kind, kind = builderSQLExpression, builderSQLExpression
		}
		if found && (unit.kind != kind || (kind == builderSQLDefinitions || kind == builderSQLLiterals) && (unit.leading != leading || unit.trailing != trailing)) {
			return fmt.Errorf("SQL fragment alternatives have incompatible syntactic units")
		}
		unit.kind, unit.leading, unit.trailing, found = kind, leading, trailing, true
	}
	if !found {
		return fmt.Errorf("SQL fragment alternatives contain no syntactic unit")
	}
	return nil
}

func (unit *builderSQLUnit) placeholder() string {
	switch unit.kind {
	case builderSQLQuery:
		return "select " + unit.name
	case builderSQLWith:
		return "with " + unit.name + " as (select 1) "
	case builderSQLDefinitions:
		text := unit.name + " as (select 1)"
		if unit.leading {
			text = "," + text
		}
		if unit.trailing {
			text += ","
		}
		return text
	case builderSQLPredicate:
		return " and " + unit.name
	case builderSQLPredicateHead:
		return unit.name + " and "
	case builderSQLUnion:
		return " union all select " + unit.name
	case builderSQLLiterals:
		text := unit.name
		if unit.leading {
			text = "," + text
		}
		if unit.trailing {
			text += ","
		}
		return text
	case builderSQLJoin:
		return " join " + unit.name + " on true"
	default:
		return unit.name
	}
}

func (c *builderSQLComposer) lexical(text string) error {
	tokens, err := builderSQLTokens(text)
	if err != nil {
		return err
	}
	for offset := 0; offset < len(text); {
		relative := strings.Index(text[offset:], c.prefix)
		if relative < 0 {
			break
		}
		start := offset + relative
		end := start
		for end < len(text) && (text[end] == '_' || text[end] >= 'a' && text[end] <= 'z' || text[end] >= '0' && text[end] <= '9') {
			end++
		}
		unit := c.units[text[start:end]]
		if unit == nil {
			return fmt.Errorf("SQL fragment has an unresolved contextual marker")
		}
		replacement := unit.placeholder()
		nameAt := strings.Index(replacement, unit.name)
		begin, finish := start-nameAt, start-nameAt+len(replacement)
		if begin < 0 || finish > len(text) || text[begin:finish] != replacement {
			return fmt.Errorf("SQL fragment joins inside a token, quote or comment")
		}
		before, after := begin, finish
		for _, token := range tokens {
			a, b := int(token.Start), int(token.End)
			if a < begin && b > begin || a < finish && b > finish {
				return fmt.Errorf("SQL fragment joins inside a token, quote or comment")
			}
			if b <= begin {
				before = a
			}
			if a >= finish {
				after = b
				break
			}
		}
		for _, arm := range unit.arms {
			count, err := checkChoiceArmLexical(arm)
			if err != nil {
				return err
			}
			left := text[before:begin]
			c.work += len(left) + len(arm) + after - finish
			if c.work > builderWorkBytesLimit {
				return fmt.Errorf("SQL fragment contextual work bound exceeded")
			}
			local, err := builderSQLTokens(left + arm + text[finish:after])
			if err != nil {
				return err
			}
			inside := 0
			for _, token := range local {
				a, b := int(token.Start), int(token.End)
				if a < len(left) && b > len(left) || a < len(left)+len(arm) && b > len(left)+len(arm) {
					return fmt.Errorf("SQL fragment joins inside a token, quote or comment")
				}
				if a >= len(left) && b <= len(left)+len(arm) {
					inside++
				}
			}
			if inside != count {
				return fmt.Errorf("SQL fragment joins inside a token, quote or comment")
			}
		}
		offset = finish
	}
	return nil
}

func (c *builderSQLComposer) parse(text string) (*pg.ParseResult, error) {
	c.depth++
	defer func() { c.depth-- }()
	if c.depth > 128 {
		return nil, fmt.Errorf("SQL fragment contextual depth bound exceeded")
	}
	c.work += len(text)
	if c.work > builderWorkBytesLimit {
		return nil, fmt.Errorf("SQL fragment contextual work bound exceeded")
	}
	if err := c.lexical(text); err != nil {
		return nil, err
	}
	if err := c.literalLists(text); err != nil {
		return nil, err
	}
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("SQL fragment has an unsupported syntactic composition: %w", err)
	}
	if err := c.expand(parsed.ProtoReflect()); err != nil {
		return nil, err
	}
	return parsed, nil
}

func (c *builderSQLComposer) expand(message protoreflect.Message) error {
	c.nodes++
	if c.nodes > builderNodeLimit {
		return fmt.Errorf("SQL fragment contextual node bound exceeded")
	}
	if query, ok := message.Interface().(*pg.SelectStmt); ok {
		if unit := c.queryMarker(query); unit != nil {
			expanded, err := c.queries(unit)
			if err != nil {
				return err
			}
			proto.Reset(query)
			proto.Merge(query, expanded)
			return nil
		}
	}
	if statement, ok := message.Interface().(interface{ GetWithClause() *pg.WithClause }); ok && statement.GetWithClause() != nil {
		if err := c.with(statement.GetWithClause()); err != nil {
			return err
		}
		if len(statement.GetWithClause().Ctes) == 0 {
			message.Clear(message.Descriptor().Fields().ByName("with_clause"))
		}
	}
	if names, scoped := c.statementBindings(message.Interface()); scoped {
		c.scopes = append(c.scopes, names)
		defer func() { c.scopes = c.scopes[:len(c.scopes)-1] }()
	}
	if node, ok := message.Interface().(*pg.Node); ok {
		if query := node.GetSelectStmt(); query != nil {
			if unit := c.queryMarker(query); unit != nil {
				expanded, err := c.queries(unit)
				if err != nil {
					return err
				}
				node.Node = &pg.Node_SelectStmt{SelectStmt: expanded}
				return nil
			}
		}
		if join := node.GetJoinExpr(); join != nil {
			if unit := c.units[join.Rarg.GetRangeVar().GetRelname()]; unit != nil && unit.kind == builderSQLJoin {
				replacement, err := c.joins(unit, join)
				if err != nil {
					return err
				}
				node.Node = replacement.Node
				return nil
			}
		}
		if expression := node.GetAExpr(); expression != nil && expression.Kind == pg.A_Expr_Kind_AEXPR_IN && expression.Rexpr.GetList() != nil {
			if err := c.literalItems(expression.Rexpr.GetList()); err != nil {
				return err
			}
		}
		if column := node.GetColumnRef(); column != nil {
			if len(column.Fields) == 1 {
				if unit := c.units[column.Fields[0].GetString_().GetSval()]; unit != nil {
					expression, err := c.expressions(unit)
					if err != nil {
						return err
					}
					node.Node = expression.Node
					return nil
				}
			}
			return c.column(node, column)
		}
		if relation := node.GetRangeVar(); relation != nil {
			if unit := c.units[relation.Relname]; unit != nil {
				replacement, err := c.relations(unit, relation)
				if err != nil {
					return err
				}
				node.Node = replacement.Node
				return nil
			}
		}
	}
	var failure error
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Message() != nil {
			if field.Name() == "with_clause" {
				return true
			}
			if field.IsList() {
				list := value.List()
				for index := range list.Len() {
					if failure = c.expand(list.Get(index).Message()); failure != nil {
						return false
					}
				}
			} else {
				failure = c.expand(value.Message())
			}
		} else if field.Kind() == protoreflect.StringKind {
			if field.IsList() {
				list := value.List()
				for index := range list.Len() {
					if strings.Contains(list.Get(index).String(), c.prefix) {
						failure = fmt.Errorf("SQL fragment choice has an unsupported identifier or grammar context")
						break
					}
				}
			} else if strings.Contains(value.String(), c.prefix) {
				failure = fmt.Errorf("SQL fragment choice has an unsupported identifier or grammar context")
			}
		}
		return failure == nil
	})
	return failure
}

func (c *builderSQLComposer) queryMarker(query *pg.SelectStmt) *builderSQLUnit {
	if len(query.TargetList) != 1 || len(query.FromClause) != 0 || query.WhereClause != nil || query.WithClause != nil || query.Larg != nil || query.Rarg != nil || len(query.SortClause) != 0 || query.LimitCount != nil || query.LimitOffset != nil || len(query.GroupClause) != 0 || query.HavingClause != nil || len(query.WindowClause) != 0 || query.IntoClause != nil || len(query.LockingClause) != 0 || len(query.DistinctClause) != 0 || len(query.ValuesLists) != 0 || query.TargetList[0].GetResTarget().GetName() != "" {
		return nil
	}
	column := query.TargetList[0].GetResTarget().GetVal().GetColumnRef()
	if len(column.GetFields()) != 1 {
		return nil
	}
	unit := c.units[column.Fields[0].GetString_().GetSval()]
	if unit != nil && (unit.kind == builderSQLQuery || unit.kind == builderSQLUnion) {
		return unit
	}
	return nil
}

func builderSQLMergeQueries(left, right *pg.SelectStmt) *pg.SelectStmt {
	if left == nil {
		return right
	}
	outputs := builderSQLIntersect(builderSQLQueryOutputs(left), builderSQLQueryOutputs(right))
	builderSQLLimitOutputs(left, outputs)
	builderSQLLimitOutputs(right, outputs)
	return &pg.SelectStmt{Op: pg.SetOperation_SETOP_UNION, All: true, Larg: left, Rarg: right}
}

func builderSQLLimitOutputs(query *pg.SelectStmt, outputs []string) {
	if query.Larg != nil {
		builderSQLLimitOutputs(query.Larg, outputs)
		builderSQLLimitOutputs(query.Rarg, outputs)
		return
	}
	for _, target := range query.TargetList {
		value := target.GetResTarget()
		if value == nil {
			continue
		}
		name := value.Name
		if name == "" {
			fields := value.GetVal().GetColumnRef().GetFields()
			if len(fields) != 0 {
				name = fields[len(fields)-1].GetString_().GetSval()
			}
		}
		fields := value.GetVal().GetColumnRef().GetFields()
		star := len(fields) != 0 && fields[len(fields)-1].GetAStar() != nil
		if star || name != "" && !slices.Contains(outputs, name) {
			value.Name = ""
			value.Val = &pg.Node{Node: &pg.Node_RowExpr{RowExpr: &pg.RowExpr{Args: []*pg.Node{value.Val}}}}
		}
	}
}

func (c *builderSQLComposer) queries(unit *builderSQLUnit) (*pg.SelectStmt, error) {
	var result *pg.SelectStmt
	for _, arm := range unit.arms {
		text := arm
		if unit.kind == builderSQLUnion {
			tokens, err := builderSQLTokens(text)
			if err != nil {
				return nil, err
			}
			tokens = builderSQLSignificant(tokens)
			if len(tokens) == 0 {
				continue
			}
			if len(tokens) < 3 || tokens[0].Token != pg.Token_UNION || tokens[1].Token != pg.Token_ALL {
				return nil, fmt.Errorf("SQL fragment set-operation tail is unsupported")
			}
			text = text[tokens[1].End:]
		}
		parsed, err := c.parse(text)
		if err != nil {
			return nil, err
		}
		if len(parsed.Stmts) != 1 || parsed.Stmts[0].Stmt.GetSelectStmt() == nil {
			return nil, fmt.Errorf("SQL fragment alternative is not one complete query")
		}
		result = builderSQLMergeQueries(result, parsed.Stmts[0].Stmt.GetSelectStmt())
	}
	if result == nil {
		return nil, fmt.Errorf("SQL fragment has no complete query alternative")
	}
	return result, nil
}

func (c *builderSQLComposer) expressions(unit *builderSQLUnit) (*pg.Node, error) {
	if unit.kind == builderSQLLiterals {
		if !unit.scalar() {
			return nil, fmt.Errorf("SQL fragment literal-list splice is outside a proved nonempty IN list")
		}
	} else if unit.kind != builderSQLExpression && unit.kind != builderSQLPredicate && unit.kind != builderSQLPredicateHead {
		return nil, fmt.Errorf("SQL fragment unit is not an expression")
	}
	var expressions []*pg.Node
	for _, arm := range unit.arms {
		text := arm
		if unit.kind == builderSQLPredicate {
			tokens, err := builderSQLTokens(text)
			if err != nil {
				return nil, err
			}
			tokens = builderSQLSignificant(tokens)
			if len(tokens) == 0 {
				continue
			}
			text = text[tokens[0].End:]
		}
		if unit.kind == builderSQLPredicateHead {
			tokens, err := builderSQLTokens(text)
			if err != nil {
				return nil, err
			}
			tokens = builderSQLSignificant(tokens)
			if len(tokens) == 0 {
				continue
			}
			text = text[:tokens[len(tokens)-1].Start]
		}
		parsed, err := c.parse("select " + text)
		if err != nil {
			return nil, err
		}
		if len(parsed.Stmts) != 1 {
			return nil, fmt.Errorf("SQL fragment expression has multiple statements")
		}
		query := parsed.Stmts[0].Stmt.GetSelectStmt()
		if query == nil || len(query.TargetList) != 1 || len(query.FromClause) != 0 || query.WhereClause != nil || query.WithClause != nil || query.Op != pg.SetOperation_SETOP_NONE || len(query.SortClause) != 0 || query.LimitCount != nil || query.LimitOffset != nil || len(query.GroupClause) != 0 || query.HavingClause != nil || len(query.WindowClause) != 0 || query.IntoClause != nil || len(query.LockingClause) != 0 || len(query.DistinctClause) != 0 || len(query.ValuesLists) != 0 {
			return nil, fmt.Errorf("SQL fragment alternative is not one complete expression")
		}
		for _, target := range query.TargetList {
			value := target.GetResTarget()
			if value == nil || value.Name != "" || len(value.Indirection) != 0 {
				return nil, fmt.Errorf("SQL fragment expression has unsupported projection syntax")
			}
			expressions = append(expressions, value.Val)
		}
	}
	if len(expressions) == 0 {
		return nil, fmt.Errorf("SQL fragment has no expression alternative")
	}
	return &pg.Node{Node: &pg.Node_RowExpr{RowExpr: &pg.RowExpr{Args: expressions}}}, nil
}

func (c *builderSQLComposer) relations(unit *builderSQLUnit, source *pg.RangeVar) (*pg.Node, error) {
	if unit.kind != builderSQLExpression {
		return nil, fmt.Errorf("SQL fragment unit is not a relation")
	}
	var result *pg.Node
	for _, arm := range unit.arms {
		text := "select 1 from " + arm
		if strings.TrimSpace(arm) == "" {
			return nil, fmt.Errorf("SQL fragment relation alternative is empty")
		}
		parsed, err := c.parse(text)
		if err != nil {
			return nil, err
		}
		if len(parsed.Stmts) != 1 {
			return nil, fmt.Errorf("SQL fragment relation has multiple statements")
		}
		query := parsed.Stmts[0].Stmt.GetSelectStmt()
		if query == nil || len(query.FromClause) != 1 || query.WhereClause != nil || query.WithClause != nil || query.Op != pg.SetOperation_SETOP_NONE || len(query.SortClause) != 0 || query.LimitCount != nil || query.LimitOffset != nil || len(query.GroupClause) != 0 || query.HavingClause != nil || len(query.WindowClause) != 0 || len(query.LockingClause) != 0 || query.IntoClause != nil || len(query.DistinctClause) != 0 || len(query.ValuesLists) != 0 {
			return nil, fmt.Errorf("SQL fragment alternative is not one complete relation")
		}
		relation := query.FromClause[0]
		if relation.GetRangeVar() == nil {
			return nil, fmt.Errorf("SQL fragment relation choice is not a base relation identifier")
		}
		if source.Schemaname != "" || source.Catalogname != "" || source.Alias != nil {
			base := relation.GetRangeVar()
			if base == nil {
				return nil, fmt.Errorf("SQL fragment relation qualification or alias is unsupported")
			}
			if source.Schemaname != "" || source.Catalogname != "" {
				if base.Schemaname != "" || base.Catalogname != "" {
					return nil, fmt.Errorf("SQL fragment relation has two schema qualifiers")
				}
				base.Schemaname, base.Catalogname = source.Schemaname, source.Catalogname
			}
			if source.Alias != nil {
				if base.Alias != nil {
					return nil, fmt.Errorf("SQL fragment relation has two aliases")
				}
				base.Alias = source.Alias
			}
		}
		base := relation.GetRangeVar()
		if base.Schemaname == "" && base.Catalogname == "" {
			c.candidates[base.Relname] = true
		}
		if result == nil {
			result = relation
		} else {
			result = pg.MakeJoinExprNode(pg.JoinType_JOIN_INNER, result, relation, nil)
		}
	}
	if result == nil {
		return nil, fmt.Errorf("SQL fragment has no relation alternative")
	}
	return result, nil
}

func (c *builderSQLComposer) column(node *pg.Node, column *pg.ColumnRef) error {
	fields := [][]*pg.Node{{}}
	changed := false
	for _, field := range column.Fields {
		unit := c.units[field.GetString_().GetSval()]
		choices := []*pg.Node{field}
		if unit != nil {
			changed = true
			if unit.kind != builderSQLExpression {
				return fmt.Errorf("SQL fragment column identifier has unsupported syntax")
			}
			choices = nil
			for _, arm := range unit.arms {
				parsed, err := c.parse("select " + arm)
				if err != nil {
					return err
				}
				if len(parsed.Stmts) != 1 {
					return fmt.Errorf("SQL fragment column identifier has multiple statements")
				}
				query := parsed.Stmts[0].Stmt.GetSelectStmt()
				if query == nil || len(query.TargetList) != 1 || len(query.FromClause) != 0 || query.WhereClause != nil || query.Op != pg.SetOperation_SETOP_NONE || len(query.SortClause) != 0 || query.LimitCount != nil || query.LimitOffset != nil || query.WithClause != nil || len(query.GroupClause) != 0 || query.HavingClause != nil || len(query.WindowClause) != 0 || len(query.LockingClause) != 0 || query.IntoClause != nil || len(query.DistinctClause) != 0 || len(query.ValuesLists) != 0 {
					return fmt.Errorf("SQL fragment column identifier is not one name")
				}
				target := query.TargetList[0].GetResTarget()
				reference := target.GetVal().GetColumnRef()
				if target.GetName() != "" || len(reference.GetFields()) != 1 {
					return fmt.Errorf("SQL fragment column identifier is not one name")
				}
				choices = append(choices, reference.Fields[0])
			}
		}
		if len(choices) == 0 || len(fields) > builderSequenceLimit/len(choices) {
			return fmt.Errorf("SQL fragment qualified-name alternative bound exceeded")
		}
		var next [][]*pg.Node
		for _, prefix := range fields {
			for _, choice := range choices {
				next = append(next, append(slices.Clone(prefix), choice))
			}
		}
		fields = next
	}
	if !changed {
		for _, field := range column.Fields {
			if strings.Contains(field.GetString_().GetSval(), c.prefix) {
				return fmt.Errorf("SQL fragment column choice joins inside an identifier")
			}
		}
		return nil
	}
	var alternatives []*pg.Node
	for _, candidate := range fields {
		alternatives = append(alternatives, pg.MakeColumnRefNode(candidate, column.Location))
	}
	node.Node = &pg.Node_RowExpr{RowExpr: &pg.RowExpr{Args: alternatives}}
	return nil
}

func (c *builderSQLComposer) with(with *pg.WithClause) error {
	if err := c.definitionSeparators(with); err != nil {
		return err
	}
	var definitions []*pg.Node
	for _, definition := range with.Ctes {
		cte := definition.GetCommonTableExpr()
		if cte == nil {
			return fmt.Errorf("SQL fragment CTE definition is unresolved")
		}
		unit := c.units[cte.Ctename]
		if unit == nil {
			c.ctes[cte.Ctename] = true
			if err := c.expand(cte.ProtoReflect()); err != nil {
				return err
			}
			definitions = append(definitions, definition)
			continue
		}
		if unit.kind != builderSQLWith && unit.kind != builderSQLDefinitions {
			return fmt.Errorf("SQL fragment CTE marker has unsupported syntax")
		}
		summary := builderSQLCTEs{must: map[string]bool{}, may: map[string]bool{}}
		outputs := map[string][]string{}
		first := true
		var order []string
		for index, arm := range unit.arms {
			text := strings.TrimSpace(arm)
			if unit.kind == builderSQLDefinitions {
				if unit.leading {
					text = strings.TrimSpace(strings.TrimPrefix(text, ","))
				}
				if unit.trailing {
					text = strings.TrimSpace(strings.TrimSuffix(text, ","))
				}
				if text != "" {
					prefix := "with "
					if with.Recursive {
						prefix = "with recursive "
					}
					text = prefix + text
				}
			}
			text += " select 1"
			parsed, err := c.parse(text)
			if err != nil {
				return err
			}
			if len(parsed.Stmts) != 1 || parsed.Stmts[0].Stmt.GetSelectStmt() == nil {
				return fmt.Errorf("SQL fragment CTE alternative is not a complete WITH unit")
			}
			query := parsed.Stmts[0].Stmt.GetSelectStmt()
			if len(query.FromClause) != 0 || query.WhereClause != nil || query.Op != pg.SetOperation_SETOP_NONE || len(query.TargetList) != 1 || query.TargetList[0].GetResTarget().GetVal().GetAConst().GetIval().GetIval() != 1 || len(query.SortClause) != 0 || query.LimitCount != nil || query.LimitOffset != nil || len(query.GroupClause) != 0 || query.HavingClause != nil || len(query.WindowClause) != 0 || query.IntoClause != nil || len(query.LockingClause) != 0 || len(query.DistinctClause) != 0 || len(query.ValuesLists) != 0 {
				return fmt.Errorf("SQL fragment WITH alternative escapes its definition unit")
			}
			envelope := &pg.CommonTableExpr{Ctename: fmt.Sprintf("%sarm_%s_%d", c.prefix, unit.name, index), Ctequery: parsed.Stmts[0].Stmt}
			definitions = append(definitions, &pg.Node{Node: &pg.Node_CommonTableExpr{CommonTableExpr: envelope}})
			present := map[string]bool{}
			for _, entry := range query.WithClause.GetCtes() {
				item := entry.GetCommonTableExpr()
				if item == nil {
					return fmt.Errorf("SQL fragment CTE alternative is unresolved")
				}
				present[item.Ctename] = true
				summary.may[item.Ctename] = true
				names := builderSQLCTEOutputs(item)
				if first {
					order = append(order, item.Ctename)
					summary.must[item.Ctename] = true
					outputs[item.Ctename] = names
				} else {
					outputs[item.Ctename] = builderSQLIntersect(outputs[item.Ctename], names)
				}
			}
			if !first {
				for name := range summary.must {
					if !present[name] {
						delete(summary.must, name)
					}
				}
			}
			first = false
		}
		for _, name := range order {
			if !summary.may[name] || !summary.must[name] {
				continue
			}
			shadow := &pg.CommonTableExpr{Ctename: name, Ctequery: &pg.Node{Node: &pg.Node_SelectStmt{SelectStmt: &pg.SelectStmt{Op: pg.SetOperation_SETOP_NONE, TargetList: []*pg.Node{pg.MakeResTargetNodeWithVal(pg.MakeAConstIntNode(1, -1), -1)}}}}}
			for _, output := range outputs[name] {
				shadow.Aliascolnames = append(shadow.Aliascolnames, pg.MakeStrNode(output))
			}
			definitions = append(definitions, &pg.Node{Node: &pg.Node_CommonTableExpr{CommonTableExpr: shadow}})
		}
	}
	with.Ctes = definitions
	return nil
}

func builderSQLIntersect(left, right []string) []string {
	var result []string
	for _, name := range left {
		if slices.Contains(right, name) {
			result = append(result, name)
		}
	}
	return result
}

func builderSQLCTEOutputs(cte *pg.CommonTableExpr) []string {
	if len(cte.Aliascolnames) != 0 {
		var result []string
		for _, name := range cte.Aliascolnames {
			result = append(result, name.GetString_().GetSval())
		}
		return result
	}
	return builderSQLQueryOutputs(cte.Ctequery.GetSelectStmt())
}

func builderSQLQueryOutputs(query *pg.SelectStmt) []string {
	if query == nil {
		return nil
	}
	if query.Larg != nil {
		return builderSQLIntersect(builderSQLQueryOutputs(query.Larg), builderSQLQueryOutputs(query.Rarg))
	}
	var result []string
	for _, target := range query.TargetList {
		value := target.GetResTarget()
		if value.GetName() != "" {
			result = append(result, value.Name)
			continue
		}
		fields := value.GetVal().GetColumnRef().GetFields()
		if len(fields) != 0 {
			if name := fields[len(fields)-1].GetString_().GetSval(); name != "" {
				result = append(result, name)
			}
		}
	}
	return result
}

func checkChoiceArmLexical(arm string) (int, error) {
	tokens, err := builderSQLTokens(arm)
	if err != nil {
		return 0, err
	}
	depth := 0
	for _, token := range tokens {
		switch token.Token {
		case pg.Token('('):
			depth++
		case pg.Token(')'):
			depth--
			if depth < 0 {
				return 0, fmt.Errorf("SQL fragment choice arm has imbalanced parentheses")
			}
		case pg.Token_SQL_COMMENT:
			if !strings.ContainsRune(arm[token.Start:], '\n') {
				return 0, fmt.Errorf("SQL fragment choice arm ends inside a line comment")
			}
		}
	}
	if depth != 0 {
		return 0, fmt.Errorf("SQL fragment choice arm has imbalanced parentheses")
	}
	return len(tokens), nil
}
