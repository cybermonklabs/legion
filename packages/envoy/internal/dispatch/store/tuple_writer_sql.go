package store

// TupleWriterSQL is the actor who wrote the row alias of graph_tuples. A row that holds no who has the actor of the
// event that caused it, for a reader who does not see that event too. A row that holds none and whose event is not
// stored answers an actor that names nobody, so that no read of it fails.
//
// The function it calls answers for any event, so take it only in the output of a select that reads the row with the
// reader's rights, never in a condition of that select. A row policy cannot take it: a login that may not run the
// function reads the table under the policy as well.
func TupleWriterSQL(alias string) string {
	return `coalesce(` + alias + `.who, public.dispatch_event_actor(` + alias + `.source_event), '{}')`
}
