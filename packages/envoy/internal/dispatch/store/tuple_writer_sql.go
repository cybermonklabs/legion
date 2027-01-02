package store

// TupleWriterSQL is the actor who wrote the row alias of graph_tuples. A row that holds no who has the actor of the
// event that caused it, for a reader who does not see that event too. A row that holds none and whose event is not
// stored answers an actor that names nobody, so that no read of it fails.
//
// The function it calls answers for any event, so take it only in the output of a select that reads the row with the
// reader's rights, never in a condition of that select. Only the request role and the tables' owner may run the
// function, and PostgreSQL asks for that right before it reads a row. So a read that the read role dispatch_reader
// makes, as a command that an operator runs does, names the columns it needs and not the writer.
func TupleWriterSQL(alias string) string {
	return `coalesce(` + alias + `.who, public.dispatch_event_actor(` + alias + `.source_event), '{}')`
}

// TupleCausesSQL reads, once each, the events that the rows of the relation rows name as their source_event and that can
// answer for a writer: those that name one project and no item of an owner. An event that names no project, or several,
// has no project of its own. It answers them in one object, held, by their ids, so that a row's own read of its event
// does not read the events of the others.
func TupleCausesSQL(rows string) string {
	return `select coalesce(jsonb_object_agg(cause.id::text, jsonb_build_object('actor', cause.actor, 'project', cause.project)), '{}') as held
			from (select distinct source_event from ` + rows + `) named
			cross join lateral (
				select e.id, e.actor, e.subject_project as project from events e
				where e.id = named.source_event and e.target_project_keys <@ array[e.subject_project] and not e.target_owner_required
				offset 0
			) cause`
}

// TupleWriterLeftOutSQL is true of the new row alias of graph_tuples that stores no who, because TupleWriterSQL answers
// the same actor from the row's event, which the relation causes holds as TupleCausesSQL answers it. project is the
// project of the row's node.
//
// A row keeps its who where its node, or a far end that is a node, is in another project than the event or in none:
// a reader can be allowed to see such a row and not its event, and row security can take the row's owner from its who.
func TupleWriterLeftOutSQL(alias, causes, project string) string {
	cause := `(select held from ` + causes + `) -> ` + alias + `.source_event::text`
	return `((` + cause + ` -> 'actor' = ` + alias + `.who) is true and ` + project + ` = ` + cause + ` ->> 'project'
			and (` + alias + `.to_kind = 'value' or ` + NodeProjectSQL(alias+`.to_kind`, alias+`.to_id`) + ` = ` + cause + ` ->> 'project'))`
}

// NodeProjectSQL is the project of the node of graph_nodes that kind and id name, and null where the store holds none.
func NodeProjectSQL(kind, id string) string {
	return `(select node.project_key from graph_nodes node where node.kind = ` + kind + ` and node.id = ` + id + `)`
}
