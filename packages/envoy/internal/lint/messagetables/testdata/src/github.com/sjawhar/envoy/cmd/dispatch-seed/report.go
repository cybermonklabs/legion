// Command dispatch-seed writes a seeded database.
package main

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// reportTables are the tables the seed's report counts (cmd/dispatch-seed/report.go): a list of
// table names a builder of SQL reads.
var reportTables = []string{"comments", "messages", "message_blocks"} // want `^messagetables: cmd/dispatch-seed/report\.go: reportTables names the message table "messages"` `reportTables names the message table "message_blocks"`

type runner struct{ t tx }

// writeMessages is the seed's writer of messages, which an entry of Allowed names.
func (r *runner) writeMessages() {
	r.t.Exec("insert into messages (id, issue_key, author, body) select * from unnest($1::uuid[], $2::text[], $3::jsonb[], $4::text[])") // allowed: an entry of Allowed
}

func main() {}
