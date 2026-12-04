package docs

// testerEventInsert is INFRA-7379's tester's negative control of the code-rules step: an insert
// of a row of events outside the broker, which eventinsert must report.
const testerEventInsert = `INSERT INTO
	events (owner_kind) VALUES ($1)`
