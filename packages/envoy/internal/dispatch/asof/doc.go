// Package asof reads Dispatch as it stood at a past time, the cut. A route that answers as_of
// runs its present statements under a context that carries the cut (WithCut). The store binds
// each statement to the cut (Bind): it puts a definition at the cut of each shadowed table that
// the statement names (a shadow, Shadows) in front of the statement as a WITH member of the same
// name, and PostgreSQL resolves the table's name to that member before the table. So a past-time
// read runs the present read's own filters, joins, order and paging. The package also holds the
// tables a past-time read reads with no shadow (MachineryTables, CutReadTables), the fields that
// a past-time answer can leave out (AbsentFields), the read of the newest event id at the
// cut that bounds an event log's page (NewestEventIDStatement), and Reads, Bind's rule for a
// read, which the store asks of a statement a failover cut.
//
// The package imports no part of the store or of the API: the store imports it.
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
