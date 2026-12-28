<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
// Package asof reconstructs content at a past-time cut while retaining present access protection.
// Shadows preserve the physical row's protection and writer provenance, including NULLs.
// Verified undelivered source identities are read from the present message row because repairs
// attach them without a dated content event; an unresolved identity is not a known-empty source.
=======
// Package asof reads Dispatch as it stood at a past time, the cut. A route that answers as_of
// runs its present statements under a context that carries the cut (WithCut). The cut decorator
// over the server's pool (Decorate) binds each statement to the cut (Bind): it puts a definition
// at the cut of each shadowed table that the statement names (a shadow, Shadows) in front of the
// statement as a WITH member of the same name, and PostgreSQL resolves the table's name to that
// member before the table. So a past-time read runs the present read's own filters, joins, order
// and paging. The package also holds the tables a past-time read reads with no shadow
// (MachineryTables, CutReadTables), the fields that a past-time answer can leave out
// (AbsentFields), and the read of the newest event id at the cut that bounds an event log's page
// (NewestEventIDStatement).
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
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
package asof
