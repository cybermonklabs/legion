// Package docs copies the moved posts' windows.
package docs

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// CopyMovedEmbeddings is the exempt copy of the moved posts' message-kind windows.
func CopyMovedEmbeddings(t tx) {
	t.Exec("select e.id from embeddings e join messages m on 'message/' || m.id = split_part(e.id, '#', 1)") // allowed: an exemption
}

// copyOther reads the same in the same package, outside the exemption.
func copyOther(t tx) {
	t.Exec("select e.id from embeddings e join messages m on true") // want `^messagetables: internal/dispatch/docs/moved_embeddings\.go: copyOther names a message table .*"join messages"`
}
