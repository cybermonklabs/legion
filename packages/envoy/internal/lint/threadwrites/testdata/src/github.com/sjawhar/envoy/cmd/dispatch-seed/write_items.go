package main

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// writeComments seeds comments, a listed site.
func writeComments(t tx) { t.Exec("insert into comments (id) values ($1)", "c") } // allowed: a listed site of cmd/dispatch-seed

// writeNotes seeds messages, with no entry.
func writeNotes(t tx) { t.Exec("insert into messages (id) values ($1)", "m") } // want `^threadwrites: cmd/dispatch-seed/write_items\.go#writeNotes insert messages writes into a thread, and`

func main() {}
