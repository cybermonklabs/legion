package api

import (
	"context"
	"net/http"
)

// derived is a context of its own type, which answers every value its embedded context holds.
type derived struct {
	context.Context
	note string
}

// postDerived begins transactions on contexts a struct literal derives from its embedded context.
func (s *server) postDerived(w http.ResponseWriter, r *http.Request) {
	commit(s.pool.Begin(&derived{Context: r.Context(), note: "request"}))
	commit(s.pool.Begin(derived{context.Background(), "nothing"}))
}
