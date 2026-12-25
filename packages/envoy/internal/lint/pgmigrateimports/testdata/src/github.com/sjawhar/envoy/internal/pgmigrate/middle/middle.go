package middle // want package:"reaches github.com/pganalyze/pg_query_go/v6 github.com/wasilibs/go-pgquery"

import pgquery "github.com/wasilibs/go-pgquery"

// Read parses a text.
func Read(sql string) any { return pgquery.Parse(sql) }
