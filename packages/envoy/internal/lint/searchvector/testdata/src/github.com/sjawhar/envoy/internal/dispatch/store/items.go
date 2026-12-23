package store

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// upsert writes a row and compares it with the row there, which an entry of Allowed names by its
// package-level value.
const upsert = "insert into search_items (kind, id, search) values ($1, $2, $3) on conflict (kind, id) do update set search = excluded.search where search_items.search is distinct from excluded.search"

// write runs upsert.
func write(t tx) {
	t.Exec(upsert)
}

// release reads the column of search_items named in a using list, which Allowed does not name.
func release(t tx) {
	t.Exec("delete from search_chunk_state st using search_items s where s.search = st.vector") // want `^searchvector: internal/dispatch/store/items\.go: release reads the search column of search_items: "delete from search_chunk_state st using search_items s where s\.search = st\.vector"`
}

// fragment reads the column of an s outside package api, where s names no row of search_items.
func fragment() string {
	return "and s.search @@ $1"
}
