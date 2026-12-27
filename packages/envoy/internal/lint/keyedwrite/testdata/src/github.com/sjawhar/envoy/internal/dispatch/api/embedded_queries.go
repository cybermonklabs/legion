package api

import _ "embed"

//go:embed update.sql
var embeddedStatement string

var (
	//go:embed update.sql
	/*
	 *SQL
	 */groupedEmbeddedStatement string
	emptyStatement              string
)
