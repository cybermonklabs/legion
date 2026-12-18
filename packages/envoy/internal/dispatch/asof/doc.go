// Package asof reads Dispatch as it stood at a past time, the cut. A route that answers as_of
// runs its present statements under a context that carries the cut (WithCut). The cut decorator
// over the server's pool (Decorate) binds each statement to the cut (BindWith): it puts a definition
// at the cut of each shadowed table that the statement names (a shadow, Shadows) in front of the
// statement as a WITH member of the same name, and PostgreSQL resolves the table's name to that
// member before the table. So a past-time read runs the present read's own filters, joins, order
// and paging. The package also holds the tables a past-time read reads with no shadow
// (MachineryTables, CutReadTables), the fields that a past-time answer can leave out
// (AbsentFields), and the read of the newest event id at the cut that bounds an event log's page
// (NewestEventIDStatement).
//
// The shadows of issues, issue_links, issue_external_links, issue_components, projects, asks,
// ask_followers, comments, messages, comment_deliveries, message_deliveries and artifacts each
// have two definitions: a history reader, which reads their entity's typed history,
// public.<table>_history, and not events, and the payload derivation of the release before the
// histories, which reads the event payloads. A trigger on events writes a history row in the
// transaction that appends its event, and a background fill writes the rows of the events before
// the trigger. Until an entity's fill is done its shadow is its payload derivation: the decorator
// reads which fills are done from the process's gate (store.HistoryGate) once for each statement
// or batch it binds outside a transaction and once for each transaction it opens, and binds by
// that set (BindWith). internal/dispatch/store/README.md says what each history holds.
//
// The package imports the store and no part of the API: its decorator wraps the store's pool
// (store.Conn), and the store imports no part of it.
//
// # Omission failures
//
// The API treats an omission as a programming error if `OmitAbsent` cannot remove the member or the
// handler names it after the response status is set.
//
// In tests, the API panics on these errors.
//
// In the server, the API logs the error. If it has not sent the status, it sends `500 INTERNAL` and
// discards the handler's body. The body can contain a current value that the records at the cut do
// not give.
//
// If the API has sent the status, it stops sending the body and aborts the response. The client
// receives an incomplete response, not a successful partial answer.
package asof
