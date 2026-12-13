package topology

// RowsINFRA8632 is rowsINFRA8632, the catch-up service's capacity rows, which the table does not
// hold yet, for the tests that read them and the inventory that counts them.
var RowsINFRA8632 = rowsINFRA8632

// RecordBytes is recordBytes, the bytes the file store takes for one message, for the tests that
// build a row's longest record and hold its size to it.
var RecordBytes = recordBytes
