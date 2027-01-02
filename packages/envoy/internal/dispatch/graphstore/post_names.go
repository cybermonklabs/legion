package graphstore

// PostKindSQL is the SQL expression kind, the kind of a node a tuple names, with a message read as
// the comment it is stored as: the release before this one stood nodes under a message, and named one
// in informed_by, by the kind message, and those tuples stay as they are. Both names hold one id and
// name one post.
func PostKindSQL(kind string) string {
	return `(case when ` + kind + ` = '` + KindMessage + `' then '` + KindComment + `' else ` + kind + ` end)`
}

// PostKindsSQL is the SQL array of the kinds the tuples name the node of the SQL expression kind by:
// kind, and for a comment message too (PostKindSQL).
func PostKindsSQL(kind string) string {
	return `array[` + kind + `, case when ` + kind + ` = '` + KindComment + `' then '` + KindMessage + `' else ` + kind + ` end]`
}

// PostKind is kind with a message read as the comment it is stored as (PostKindSQL).
func PostKind(kind string) string {
	if kind == KindMessage {
		return KindComment
	}
	return kind
}
