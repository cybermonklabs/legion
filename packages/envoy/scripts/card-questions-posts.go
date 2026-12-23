package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func cardPostsSQL() string {
	return `select json_build_object(
		'messages', coalesce((select json_agg(json_build_object('id', id, 'body', body)) from messages), '[]'),
		'asks', coalesce((select json_agg(json_build_object('id', a.id, 'question', a.question,
			'options', a.options, 'answer', ` + asks.NodeAnswerJSONOf("a") + `,
			'node_present', exists (select 1 from graph_nodes n
				where a.node_kind = '` + graphstore.KindAsk + `' and a.node_address = a.id::text
				  and n.kind = a.node_kind and n.id = a.node_address and n.state <> '` + graphstore.StateGone + `'
			))) from asks a), '[]'))`
}

func main() {
	fmt.Println(cardPostsSQL())
}
