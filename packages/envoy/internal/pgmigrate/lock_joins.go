package pgmigrate

import (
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

func (s *expressionScope) joinComparisons(join *pg_query.JoinExpr, left, right []string) error {
	using := []string(names(join.GetUsingClause()))
	if join.GetIsNatural() {
		for _, a := range left {
			for _, column := range s.bindings[a].columns {
				for _, b := range right {
					if slices.ContainsFunc(s.bindings[b].columns, func(candidate expressionColumn) bool { return candidate.name == column.name }) && !slices.Contains(using, column.name) {
						using = append(using, column.name)
					}
				}
			}
		}
	}
	for _, column := range using {
		leftAlias, rightAlias := "", ""
		for _, alias := range left {
			if slices.ContainsFunc(s.bindings[alias].columns, func(candidate expressionColumn) bool { return candidate.name == column }) {
				leftAlias = alias
				break
			}
		}
		for _, alias := range right {
			if slices.ContainsFunc(s.bindings[alias].columns, func(candidate expressionColumn) bool { return candidate.name == column }) {
				rightAlias = alias
				break
			}
		}
		if leftAlias == "" || rightAlias == "" {
			continue
		}
		if err := s.operatorTypes(pgx.Identifier{"="}, expressionReference(leftAlias, column), expressionReference(rightAlias, column), 0); err != nil {
			return err
		}
		merged := s.bindings["\x00using"]
		for _, candidate := range s.bindings[leftAlias].columns {
			if candidate.name == column {
				merged.columns = append(merged.columns, candidate)
				break
			}
		}
		s.bindings["\x00using"] = merged
	}
	return nil
}
