package unregisteredtest

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func Seed(exec func(string)) {
	exec("insert into issues (key, parent_key) values ('CORE-1', null)")
	exec("insert into asks (question) values ('fixture?')")
	exec("insert into comments (body) values ('fixture')")
	exec("insert into messages (body) values ('fixture')")
	exec("insert into document_blocks (block_id) values ('b1')")
	exec("insert into graph_nodes (kind) values ('ask')")
	exec("insert into graph_tuples (kind) values ('mentions')")
}

func WriteStore() { graphstore.Write() }
