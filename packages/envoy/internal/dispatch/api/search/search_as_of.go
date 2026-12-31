package search

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func writeSearchNotFilled(w http.ResponseWriter, r *http.Request, cut asof.Cut, refusal *store.TextVersionsNotReachedError) {
	if !refusal.Reached {
		core.WriteError(w, r, apicode.AsOfSearchNotFilled,
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")
		return
	}
	reach := asof.CutAt(refusal.Reach).String()
	w.Header().Set(contracts.DispatchAsOfFilledThroughHeader, reach)
	core.WriteError(w, r, apicode.AsOfSearchNotFilled,
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")
}
