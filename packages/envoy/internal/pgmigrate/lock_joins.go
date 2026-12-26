package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func expressionReference(alias, column string) *pg_query.Node {
	return &pg_query.Node{Node: &pg_query.Node_ColumnRef{ColumnRef: &pg_query.ColumnRef{Fields: []*pg_query.Node{
		{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: alias}}},
		{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: column}}},
	}}}}
}

func (s *expressionScope) joinColumns(join *pg_query.JoinExpr, left, right []string, execute bool) ([]expressionColumn, error) {
	var leftColumns, rightColumns []expressionColumn
	for _, alias := range left {
		leftColumns = append(leftColumns, s.bindings[alias].columns...)
	}
	for _, alias := range right {
		rightColumns = append(rightColumns, s.bindings[alias].columns...)
	}
	using := []string(names(join.GetUsingClause()))
	if join.GetIsNatural() {
		for _, column := range leftColumns {
			if slices.ContainsFunc(rightColumns, func(candidate expressionColumn) bool { return candidate.name == column.name }) && !slices.Contains(using, column.name) {
				using = append(using, column.name)
			}
		}
	}
	var columns []expressionColumn
	for _, name := range using {
		a := slices.IndexFunc(leftColumns, func(column expressionColumn) bool { return column.name == name })
		b := slices.IndexFunc(rightColumns, func(column expressionColumn) bool { return column.name == name })
		if a < 0 || b < 0 {
			continue
		}
		typeID, other := leftColumns[a].typeID, rightColumns[b].typeID
		if execute {
			holds := func(alias string) bool {
				return slices.ContainsFunc(s.bindings[alias].columns, func(column expressionColumn) bool { return column.name == name })
			}
			leftReference := expressionReference(left[slices.IndexFunc(left, holds)], name)
			rightReference := expressionReference(right[slices.IndexFunc(right, holds)], name)
			if err := s.operatorTypes(pgx.Identifier{"="}, leftReference, rightReference, 0); err != nil {
				return nil, err
			}
		}
		if typeID != other {
			common := s.commonTypeID
			if execute {
				common = s.commonTypes
			}
			var err error
			if typeID, err = common([]uint32{typeID, other}); err != nil {
				return nil, err
			}
		}
		column := leftColumns[a]
		if join.GetJointype() == pg_query.JoinType_JOIN_RIGHT {
			column = rightColumns[b]
		} else if join.GetJointype() == pg_query.JoinType_JOIN_FULL {
			column.attribute = columnIdentity{}
		}
		column.typeID = typeID
		columns = append(columns, column)
	}
	for _, input := range [][]expressionColumn{leftColumns, rightColumns} {
		for _, column := range input {
			if !slices.Contains(using, column.name) {
				columns = append(columns, column)
			}
		}
	}
	return columns, nil
}

func (s *expressionScope) bindJoin(join *pg_query.JoinExpr, start int, columns []expressionColumn) {
	s.order = s.order[:start]
	if alias := join.GetAlias(); alias != nil {
		s.bind(alias.GetAliasname(), renameExpressionColumns(columns, alias.GetColnames()))
		return
	}
	s.bind(fmt.Sprintf("\x00join%d", len(s.bindings)), columns)
}
