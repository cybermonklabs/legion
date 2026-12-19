package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// Row is a row of this package's own.
type Row struct{}

// server is what the process keeps between requests.
type server struct {
	deps  int
	keys  []string                       // allowed: issue keys, no fact
	note  int                            // allowed: a comment that names legionfacts.Row is no field of it
	facts map[string]legionfacts.Row     // want `^boardreadpath: the server holds the facts between requests: its field facts is a map\[string\]legionfacts\.Row, and the board reads the facts per request, so a process keeps no population of them$`
	pop   *metrics.Population            // want `^boardreadpath: the server holds the facts between requests: its field pop is a \*metrics\.Population`
	rows  []Row                          // want `^boardreadpath: the server holds the facts between requests: its field rows is a \[\]Row`
	cache struct{ byKey map[string]Row } // want `^boardreadpath: the server holds the facts between requests: its field cache is a struct\{byKey map\[string\]Row\}`

	serverSearchState     // allowed: its fields are server's own (server_search_state.go)
	legionfacts.Row       // want `^boardreadpath: the server holds the facts between requests: its field Row is a legionfacts\.Row, and the board reads the facts per request, so a process keeps no population of them$`
	shadowed          int // allowed: an int, whose name shadows serverMoreState.shadowed
	serverMoreState       // allowed: its fields are server's own, shadowed or not (server_more_state.go)
	serverOtherState      // allowed: a second path to serverSharedState, whose fields are reported once
}
