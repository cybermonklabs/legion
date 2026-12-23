package api

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// counts reads the column of search_items by an alias of the table, in capitals across lines, by
// the table's name, and by an alias beside a join of another table.
func counts(t tx) {
	t.Exec("select count(*) from search_items s where s.search @@ $1")                               // want `^searchvector: internal/dispatch/api/search\.go: counts reads the search column of search_items: "select count\(\*\) from search_items s where s\.search @@ \$1"\. a document's row and an item's over the row bound hold an empty search, whose lexemes their search chunks hold\. Test the vector the row is read by \(store\.SearchItemVector\), or name the reader in searchvector\.Allowed with the reason$`
	t.Exec("SELECT 1\n\t  FROM public.search_items AS x\n\t WHERE x.search @@ $1")                   // want `^searchvector: internal/dispatch/api/search\.go: counts reads the search column of search_items: "select 1 from public\.search_items as x where x\.search @@ \$1"`
	t.Exec("update search_items set text = $2 where search_items.search is null")                    // want `^searchvector: internal/dispatch/api/search\.go: counts reads .*search_items\.search is null`
	t.Exec("select length(s.search) from search_items s join search_chunk_state st on st.id = s.id") // want `^searchvector: internal/dispatch/api/search\.go: counts reads .*length\(s\.search\)`
}

// filter is a fragment of a statement over search_items s, which binds s to no relation.
func filter() string {
	return "and ($3 = '' or s.search @@ $3::tsquery)" // want `^searchvector: internal/dispatch/api/search\.go: filter reads the search column of search_items: "and \(\$3 = '' or s\.search @@ \$3::tsquery\)"`
}

// keeps reads no search column of search_items: the vector a row is read by, the column of
// another table named s, of a subquery named s, of a relation built at run time named s, a longer
// column, another table's column, and a write of the column.
func keeps(t tx, relation string) {
	t.Exec("select 1 from search_items s where search_items_vector(s.kind, s.id, s.search) @@ $1")
	t.Exec("select issue_search_effective(i.search, s.search) from issues i left join issue_spec_search s on s.issue_key = i.key")
	t.Exec("select s.search from (select d.search from document_search d) s")
	t.Exec("select s.search from " + relation + " s where s.created_at > $1")
	t.Exec("select s.search_whole from search_items s")
	t.Exec("select d.search from document_search d where d.search @@ $1")
	t.Exec("update search_items set search = $3 where kind = $1 and id = $2")
}

// rowArm reads the column through a GIN of search_items, which an entry of Allowed names.
func rowArm() string {
	return "s.kind <> 'document' and s.search @@ $1"
}

// tied reads the column outside any function: the fold reads its value and its declaring name,
// each a statement.
var tied = "select s.id, s.search from search_items s where s.id = any($1)" // want `^searchvector: internal/dispatch/api/search\.go: tied reads ` `^searchvector: internal/dispatch/api/search\.go: tied reads `
