package api

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

var store = &plantstore.Store{}

// handleDrops calls each stop of the tree and drops what each answers.
func (s *server) handleDrops(w http.ResponseWriter, r *http.Request) {
	text := r.Method
	ctx := r.Context()
	holder := &requestHolder{w: w, r: r}
	var kept error
	var concrete *plantstore.ForeignError
	_ = countLogged(ctx, text)
	_ = settleError(text)
	_ = settleCode(text)
	_ = settleConcrete(text)
	_ = settleWriter(w, text)
	_ = settleWithCallback(text, nil)
	_ = settleWithChannel(text, nil)
	_ = settleStruct(text)
	_ = settleSlice(text)
	_ = settleMapKey(text)
	_ = settlePointer(text)
	_ = settleFunc(text)
	_ = settleChan(text)
	_ = settleAny(text)
	_ = settleRouted(text)
	_ = store.Settle(text)
	_, _ = readBlocks(ctx, text)
	_ = s.settleReturns(1)
	_ = s.settleWrapped(1)
	_ = s.settleJoined(1)
	_ = s.settleAssigned(1)
	_ = s.settleBuilt(1)
	_ = s.settleClosure(1)
	_ = s.settleGroup(1)
	_ = s.settleDeferred(1)
	_ = s.settleSwitched(1)
	_ = s.settleAsserted(1)
	_ = s.settleAsOwn(1)
	_ = s.settleAsOther(1)
	_ = s.settleIsOther(1)
	_ = s.settleNamed(1)
	_ = s.settleMethodValue(1)
	_ = s.settleThrough(1)
	_ = trees.countChannel(text)
	_ = trees.countField(text)
	_ = countPackageVar(text)
	_, _ = settleThroughChannel(text)
	if _, err := scanPage(text); err != nil {
		slog.Warn("scan the page", "error", err)
	}
	_ = settleThroughCallback(text, func(err error) { slog.Warn("settle the count", "error", err) })
	_ = settleLoggedBeneath(text)
	_ = countPointer(text, &kept)
	_ = countCaptured(text)
	_ = countPanics(text)
	_ = countReported(text)
	_ = countConcrete(text, &concrete)
	_ = countGoCaptured(text)
	_ = countGoChannel(text)
	_ = countWaitGroup(text)
	_ = trees.countSwapped(text)
	_ = countMapAlias(text)
	_ = countGoroutineStore(text)
	_ = countIntoHolder(holder, text)
	_ = s.countIntoWriter(holder, text)
	_ = countIntoSlice(text, make([]error, 1))
	_ = trees.countReceiverMapAlias(text)
	_ = trees.countMapKey(text)
	_ = trees.countMapLiteralKey(text)
}

func (s *server) judgeDrops(input string) (*ruleAtCall, error) { return nil, nil }
