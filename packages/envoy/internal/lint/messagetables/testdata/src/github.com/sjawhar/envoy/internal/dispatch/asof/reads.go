// Package asof lists the tables a past-time read reads.
package asof

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// CutReadTables is the exempt holder of its package, whose exemption names no file.
func CutReadTables(t tx) {
	t.Exec("select e.id from embeddings e join messages m on 'message/' || m.id = split_part(e.id, '#', 1)") // allowed: an exemption
}

// readOther reads the same in the same package, outside the exemption.
func readOther(t tx) {
	t.Exec("select e.id from embeddings e join messages m on true") // want `^messagetables: internal/dispatch/asof/reads\.go: readOther names a message table .*"join messages"`
}
