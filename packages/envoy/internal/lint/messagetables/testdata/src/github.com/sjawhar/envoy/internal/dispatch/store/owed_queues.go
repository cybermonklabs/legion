package store

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// MarkMovedPostsCopyDone holds the copy's statement under an exempt holder's name, in another file of the
// package, which no exemption covers.
func MarkMovedPostsCopyDone(t tx, queue string) {
	t.Exec("delete from " + queue + " c using messages m where m.id = c.id") // want `^messagetables: internal/dispatch/store/owed_queues\.go: MarkMovedPostsCopyDone names a message table .*"using messages"`
}

// init holds the same statement, which no exemption covers in any file.
func init() {
	tx{}.Exec("select 1 from messages") // want `^messagetables: internal/dispatch/store/owed_queues\.go: init names a message table .*"from messages"`
}
