package store

import (
	"fmt"
	"testing"
)

// The transport key a/b/c denotes kind a and full id b/c. A raw tuple
// whose kind is a/b and id is c must not alias that held address at C6.
func TestMigrationCloseKeepsFromEndKindSeparateFromFullID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, kind, id, code string }{
		{"full_id_with_slash", "a", "b/c", ""},
		{"slash_in_kind_is_another_address", "a/b", "c", "GX006"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := accountingOpen(nil, []string{"a"}, []string{"b/c"})
			body += fmt.Sprintf(`insert into graph_tuples
				(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values (%s, %s, 'title', 'value', 'full-address', now(), %s::jsonb, 0);`,
				accountingLiteral(row.kind), accountingLiteral(row.id), accountingOwnWho())
			body += `select set_config('dispatch.graph_noted_seqs', jsonb_build_array(currval('graph_tuples_seq_seq'))::text, true);`
			accountingRun(t, accountingStore(t), body+accountingFinish, row.code, "graph_tx_close")
		})
	}
}
