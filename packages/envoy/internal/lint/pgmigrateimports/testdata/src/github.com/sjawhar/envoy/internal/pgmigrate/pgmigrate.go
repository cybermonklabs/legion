package pgmigrate // want package:"reaches github.com/pganalyze/pg_query_go/v6 github.com/wasilibs/go-pgquery"

import (
	"strings" // allowed: the standard library reaches no refused package

	pg_query "github.com/pganalyze/pg_query_go/v6"       // want `^pgmigrateimports: pgmigrate imports github\.com/pganalyze/pg_query_go/v6, which reaches github\.com/pganalyze/pg_query_go/v6: every Dispatch and broker binary and its tests link pgmigrate, and a cgo build of that package links libpg_query's C parser, whose init runs in each of them; read libpg_query's JSON with go-pgquery's parser package, or put the code in a package of its own, as columnsource is$`
	"github.com/sjawhar/envoy/internal/pgmigrate/middle" // want `^pgmigrateimports: pgmigrate imports github\.com/sjawhar/envoy/internal/pgmigrate/middle, which reaches github\.com/pganalyze/pg_query_go/v6, github\.com/wasilibs/go-pgquery:`
	pgquery "github.com/wasilibs/go-pgquery"             // want `^pgmigrateimports: pgmigrate imports github\.com/wasilibs/go-pgquery, which reaches github\.com/pganalyze/pg_query_go/v6, github\.com/wasilibs/go-pgquery:`
	"github.com/wasilibs/go-pgquery/parser"              // allowed: the parser package links no cgo parser
	ish "github.com/wasilibs/go-pgqueryish"              // allowed: a path that only starts like go-pgquery is no package of it
)

// Names joins what the package names.
func Names(sql string) string {
	_ = pg_query.ParseResult{}
	_ = middle.Read(sql)
	_ = pgquery.Parse(sql)
	out, _ := parser.ParseToJSON(sql)
	return strings.Join([]string{out, ish.Name}, " ")
}
