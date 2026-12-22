package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// serverSearchState is state server embeds, so Go promotes its fields to server's own.
type serverSearchState struct {
	queries int                        // allowed: a count, no fact
	cached  map[string]legionfacts.Row // want `^boardreadpath: the server holds the facts between requests: its field serverSearchState\.cached is a map\[string\]legionfacts\.Row, and the board reads the facts per request, so a process keeps no population of them$`

	serverInnerState // allowed: its fields are server's own too, one level deeper
}

// serverInnerState is state serverSearchState embeds, and it embeds serverSearchState and server
// back: two cycles of embedded structs.
type serverInnerState struct {
	population *metrics.Population // want `^boardreadpath: the server holds the facts between requests: its field serverSearchState\.serverInnerState\.population is a \*metrics\.Population,`

	*serverSearchState // allowed: the cycle, whose fields are reported once
	*server            // allowed: the cycle back to server, whose fields are reported once
	sync.Mutex         // allowed: a struct of another package, which holds no fact
}
