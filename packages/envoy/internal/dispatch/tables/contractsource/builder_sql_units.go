package contractsource

import (
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

func (c *builderSQLComposer) literalTokens(text string, tokens []*pg.ScanToken) bool {
	for _, token := range tokens {
		if token.Token == pg.Token_SCONST || token.Token == pg.Token(',') {
			continue
		}
		unit := c.units[text[token.Start:token.End]]
		if token.Token != pg.Token_IDENT || unit == nil || unit.kind != builderSQLLiterals {
			return false
		}
	}
	return len(tokens) != 0
}

func (unit *builderSQLUnit) scalar() bool {
	return unit != nil && unit.scalarLiteral
}

func (c *builderSQLComposer) literalLists(text string) error {
	tokens, err := builderSQLTokens(text)
	if err != nil {
		return err
	}
	tokens = builderSQLSignificant(tokens)
	memo := map[*builderSQLUnit][2]uint8{}
	for index := 1; index < len(tokens); index++ {
		if tokens[index-1].Token != pg.Token_IN_P || tokens[index].Token != pg.Token('(') {
			continue
		}
		if index+1 < len(tokens) && (tokens[index+1].Token == pg.Token_SELECT || tokens[index+1].Token == pg.Token_WITH) {
			continue
		}
		depth, end, symbolic := 0, index+1, false
		for ; end < len(tokens); end++ {
			token := tokens[end]
			if token.Token == pg.Token(')') {
				if depth == 0 {
					break
				}
				depth--
			}
			if depth == 0 && token.Token == pg.Token_IDENT {
				unit := c.units[text[token.Start:token.End]]
				if unit != nil && unit.kind == builderSQLLiterals && !unit.scalar() {
					symbolic = true
				}
			}
			if token.Token == pg.Token('(') {
				depth++
			}
		}
		if !symbolic {
			continue
		}
		if end == len(tokens) {
			return fmt.Errorf("SQL fragment literal list is incomplete")
		}
		states, err := c.literalStates(text, tokens[index+1:end], 1, memo)
		if err != nil {
			return err
		}
		if states != 2 {
			return fmt.Errorf("SQL fragment literal list has an empty or dangling-separator alternative")
		}
	}
	return nil
}

func (c *builderSQLComposer) literalStates(text string, tokens []*pg.ScanToken, states uint8, memo map[*builderSQLUnit][2]uint8) (uint8, error) {
	for index, token := range tokens {
		c.work++
		if c.work > builderWorkBytesLimit {
			return 0, fmt.Errorf("SQL fragment contextual work bound exceeded")
		}
		switch token.Token {
		case pg.Token_SCONST:
			if states != 1 {
				return 0, fmt.Errorf("SQL fragment literal list is missing a separator")
			}
			states = 2
		case pg.Token(','):
			owned := false
			if index > 0 {
				prior := tokens[index-1]
				unit := c.units[text[prior.Start:prior.End]]
				owned = unit != nil && unit.kind == builderSQLLiterals && unit.trailing && prior.End == token.Start
			}
			if index+1 < len(tokens) {
				next := tokens[index+1]
				unit := c.units[text[next.Start:next.End]]
				owned = owned || unit != nil && unit.kind == builderSQLLiterals && unit.leading && token.End == next.Start
			}
			if owned {
				continue
			}
			if states != 2 {
				return 0, fmt.Errorf("SQL fragment literal list has an extra separator")
			}
			states = 1
		default:
			unit := c.units[text[token.Start:token.End]]
			if token.Token != pg.Token_IDENT || unit == nil || unit.kind != builderSQLLiterals {
				return 0, fmt.Errorf("SQL fragment literal-list splice contains an unsupported expression")
			}
			var next uint8
			for state := range 2 {
				input := uint8(1 << state)
				if states&input == 0 {
					continue
				}
				cached := memo[unit]
				if cached[state] == 0 {
					for _, arm := range unit.arms {
						armTokens, err := builderSQLTokens(arm)
						if err != nil {
							return 0, err
						}
						output, err := c.literalStates(arm, builderSQLSignificant(armTokens), input, memo)
						if err != nil {
							return 0, err
						}
						cached[state] |= output
					}
					memo[unit] = cached
				}
				next |= cached[state]
			}
			states = next
		}
	}
	return states, nil
}

func (c *builderSQLComposer) literalItems(list *pg.List) error {
	var result []*pg.Node
	for _, item := range list.Items {
		fields := item.GetColumnRef().GetFields()
		if len(fields) != 1 {
			result = append(result, item)
			continue
		}
		unit := c.units[fields[0].GetString_().GetSval()]
		if unit == nil || unit.kind != builderSQLLiterals {
			result = append(result, item)
			continue
		}
		values, err := c.literalValues(unit)
		if err != nil {
			return err
		}
		result = append(result, values...)
	}
	list.Items = result
	return nil
}

func (c *builderSQLComposer) literalValues(unit *builderSQLUnit) ([]*pg.Node, error) {
	if values, exists := c.literals[unit]; exists {
		return values, nil
	}
	var values []*pg.Node
	for _, arm := range unit.arms {
		tokens, err := builderSQLTokens(arm)
		if err != nil {
			return nil, err
		}
		for _, token := range builderSQLSignificant(tokens) {
			if token.Token == pg.Token(',') {
				continue
			}
			if token.Token == pg.Token_SCONST {
				parsed, err := c.parse("select " + arm[token.Start:token.End])
				if err != nil {
					return nil, err
				}
				values = append(values, parsed.Stmts[0].Stmt.GetSelectStmt().TargetList[0].GetResTarget().Val)
			} else {
				child := c.units[arm[token.Start:token.End]]
				if child == nil || child.kind != builderSQLLiterals {
					return nil, fmt.Errorf("SQL fragment literal-list value is unsupported")
				}
				nested, err := c.literalValues(child)
				if err != nil {
					return nil, err
				}
				values = append(values, nested...)
			}
			c.nodes++
			if c.nodes > builderNodeLimit {
				return nil, fmt.Errorf("SQL fragment contextual node bound exceeded")
			}
		}
	}
	c.literals[unit] = values
	return values, nil
}

func (c *builderSQLComposer) bindings(nodes []*pg.Node) []string {
	var names []string
	for _, node := range nodes {
		switch {
		case node.GetRangeVar() != nil:
			relation := node.GetRangeVar()
			name := relation.Relname
			if relation.Alias != nil {
				name = relation.Alias.Aliasname
			}
			if c.units[relation.Relname] != nil {
				name = "*"
			}
			names = append(names, name)
		case node.GetJoinExpr() != nil:
			join := node.GetJoinExpr()
			if join.Alias != nil {
				names = append(names, join.Alias.Aliasname)
			} else {
				names = append(names, c.bindings([]*pg.Node{join.Larg, join.Rarg})...)
			}
		case node.GetRangeSubselect() != nil:
			names = append(names, node.GetRangeSubselect().Alias.GetAliasname())
		case node.GetRangeFunction() != nil:
			names = append(names, node.GetRangeFunction().Alias.GetAliasname())
		case node.GetRangeTableFunc() != nil:
			names = append(names, node.GetRangeTableFunc().Alias.GetAliasname())
		case node.GetJsonTable() != nil:
			names = append(names, node.GetJsonTable().Alias.GetAliasname())
		case node.GetRangeTableSample() != nil:
			names = append(names, c.bindings([]*pg.Node{node.GetRangeTableSample().Relation})...)
		}
	}
	return names
}

func (c *builderSQLComposer) statementBindings(message any) ([]string, bool) {
	var nodes []*pg.Node
	switch statement := message.(type) {
	case *pg.SelectStmt:
		nodes = statement.FromClause
	case *pg.InsertStmt:
		nodes = []*pg.Node{{Node: &pg.Node_RangeVar{RangeVar: statement.Relation}}}
	case *pg.UpdateStmt:
		nodes = append([]*pg.Node{{Node: &pg.Node_RangeVar{RangeVar: statement.Relation}}}, statement.FromClause...)
	case *pg.DeleteStmt:
		nodes = append([]*pg.Node{{Node: &pg.Node_RangeVar{RangeVar: statement.Relation}}}, statement.UsingClause...)
	case *pg.MergeStmt:
		nodes = []*pg.Node{{Node: &pg.Node_RangeVar{RangeVar: statement.Relation}}, statement.SourceRelation}
	default:
		return nil, false
	}
	names := c.bindings(nodes)
	if _, insert := message.(*pg.InsertStmt); insert {
		names = append(names, "excluded", "old", "new")
	}
	return names, true
}

func builderSQLFromUnit(query *pg.SelectStmt) bool {
	return query != nil && len(query.TargetList) == 1 && query.TargetList[0].GetResTarget().GetName() == "" && query.TargetList[0].GetResTarget().GetVal().GetAConst().GetIval().GetIval() == 1 && len(query.FromClause) == 1 && query.WhereClause == nil && query.WithClause == nil && query.Op == pg.SetOperation_SETOP_NONE && len(query.SortClause) == 0 && query.LimitCount == nil && query.LimitOffset == nil && len(query.GroupClause) == 0 && query.HavingClause == nil && len(query.WindowClause) == 0 && query.IntoClause == nil && len(query.LockingClause) == 0 && len(query.DistinctClause) == 0 && len(query.ValuesLists) == 0
}

func (c *builderSQLComposer) joins(unit *builderSQLUnit, source *pg.JoinExpr) (*pg.Node, error) {
	if source.Alias != nil || source.JoinUsingAlias != nil || source.IsNatural || len(source.UsingClause) != 0 {
		return nil, fmt.Errorf("SQL fragment JOIN marker has unsupported aliases or column merging")
	}
	if !source.Quals.GetAConst().GetBoolval().GetBoolval() {
		return nil, fmt.Errorf("SQL fragment JOIN condition crosses its unit boundary")
	}
	if err := c.expand(source.Larg.ProtoReflect()); err != nil {
		return nil, err
	}
	result := source.Larg
	for _, arm := range unit.arms {
		if strings.TrimSpace(arm) == "" {
			continue
		}
		anchor := c.prefix + "join_input"
		text := "select 1 from " + anchor + " " + arm
		c.work += len(text)
		if c.work > builderWorkBytesLimit {
			return nil, fmt.Errorf("SQL fragment contextual work bound exceeded")
		}
		if err := c.lexical(arm); err != nil {
			return nil, err
		}
		if err := c.literalLists(arm); err != nil {
			return nil, err
		}
		parsed, err := pgquery.Parse(text)
		if err != nil {
			return nil, fmt.Errorf("SQL fragment JOIN alternative is incomplete: %w", err)
		}
		if len(parsed.Stmts) != 1 || !builderSQLFromUnit(parsed.Stmts[0].Stmt.GetSelectStmt()) {
			return nil, fmt.Errorf("SQL fragment JOIN alternative escapes its relation unit")
		}
		join := parsed.Stmts[0].Stmt.GetSelectStmt().FromClause[0].GetJoinExpr()
		if join == nil || join.Larg.GetRangeVar().GetRelname() != anchor || join.Alias != nil || join.JoinUsingAlias != nil || join.IsNatural || len(join.UsingClause) != 0 {
			return nil, fmt.Errorf("SQL fragment JOIN alternative is not one complete base-relation JOIN")
		}
		base := join.Rarg.GetRangeVar()
		if base == nil || len(base.Alias.GetColnames()) != 0 || c.units[base.Relname] != nil {
			return nil, fmt.Errorf("SQL fragment JOIN alternative requires a fixed base binding")
		}
		if err := c.expand(join.Rarg.ProtoReflect()); err != nil {
			return nil, err
		}
		for _, name := range c.bindings([]*pg.Node{join.Rarg}) {
			for index, scope := range c.scopes {
				if slices.Contains(scope, name) || index < len(c.scopes)-1 && slices.Contains(scope, "*") {
					return nil, fmt.Errorf("SQL fragment JOIN alternative shadows an enclosing binding")
				}
			}
		}
		if base.Schemaname == "" && base.Catalogname == "" {
			c.candidates[base.Relname] = true
		}
		if join.Quals != nil {
			if err := c.expand(join.Quals.ProtoReflect()); err != nil {
				return nil, err
			}
		}
		join.Larg = result
		result = &pg.Node{Node: &pg.Node_JoinExpr{JoinExpr: join}}
	}
	return result, nil
}

func (c *builderSQLComposer) definitionSeparators(with *pg.WithClause) error {
	required := make([]bool, len(with.Ctes))
	for index, definition := range with.Ctes {
		unit := c.units[definition.GetCommonTableExpr().GetCtename()]
		required[index] = unit == nil || !builderSQLEmptyArm(unit)
	}
	for index, definition := range with.Ctes {
		unit := c.units[definition.GetCommonTableExpr().GetCtename()]
		if unit != nil && unit.kind == builderSQLWith && len(with.Ctes) != 1 {
			return fmt.Errorf("SQL fragment WITH-prefix choice crosses a definition separator")
		}
		if unit == nil || !builderSQLEmptyArm(unit) {
			continue
		}
		if unit.kind == builderSQLWith && len(with.Ctes) == 1 {
			continue
		}
		anchored := false
		if unit.kind == builderSQLDefinitions && unit.leading != unit.trailing {
			if unit.leading {
				anchored = slices.Contains(required[:index], true)
			} else {
				anchored = slices.Contains(required[index+1:], true)
			}
		}
		if !anchored {
			return fmt.Errorf("SQL fragment optional CTE definition has no required separator anchor")
		}
	}
	return nil
}

func builderSQLEmptyArm(unit *builderSQLUnit) bool {
	for _, arm := range unit.arms {
		if strings.TrimSpace(arm) == "" {
			return true
		}
	}
	return false
}
