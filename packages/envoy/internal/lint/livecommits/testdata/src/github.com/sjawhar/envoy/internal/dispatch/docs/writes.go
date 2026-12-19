package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

// publishLiveWrite publishes a write into the room.
func (s *Service) publishLiveWrite(live *crdt.Doc, update []byte) error {
	return s.publishLiveUpdate(live, update) // allowed: a commit call in a method a row exercises through a package-level list
}

// publishLiveUpdate publishes an update into the room.
func (s *Service) publishLiveUpdate(live *crdt.Doc, update []byte) error {
	return s.applyCaptured(live, update) // allowed: a commit call in a method a row exercises through a package-level list
}

// applyCaptured applies an update and captures what it changed.
func (s *Service) applyCaptured(live *crdt.Doc, update []byte) error {
	return crdt.ApplyUpdateV1(live, update, nil) // allowed: an apply of crdt in a method a row exercises through a package-level list
}

// catchUpRoom catches the room up with the other replicas.
func (s *Service) catchUpRoom(live *crdt.Doc, batch [][]byte) error {
	return s.applyRemoteBatch(live, batch) // allowed: a commit call in a method a row's own list names
}

// applyRemoteBatch applies a batch of the other replicas' updates.
func (s *Service) applyRemoteBatch(live *crdt.Doc, batch [][]byte) error {
	return live.TransactE(func(*crdt.Transaction) error { return nil }) // allowed: a transaction in a method a row's own list names
}

// applySuppressed applies a repair without echoing it.
func (s *Service) applySuppressed(live *crdt.Doc, update []byte) error {
	return s.applyCaptured(live, update) // allowed: a commit call in a method the list an append spreads names
}

// rewriteLiveWith rewrites the room in one transaction.
func rewriteLiveWith(live *crdt.Doc, fn func(*crdt.Transaction)) {
	live.Transact(fn) // allowed: a transaction in a function the list an append spreads names
}

// rewriteLive rewrites the room.
func rewriteLive(live *crdt.Doc) {
	rewriteLiveWith(live, func(*crdt.Transaction) {}) // allowed: a commit call in a function an append's first list names
}

// commitRepairs commits the settlement's repairs.
func (r *settlement) commitRepairs(live *crdt.Doc) {
	rewriteLive(live) // allowed: a commit call in a method an append's first list names
}

// stampBlockIDs stamps the blocks that lack an id.
func stampBlockIDs(live *crdt.Doc) {
	rewriteLiveWith(live, func(*crdt.Transaction) {}) // allowed: a commit call in a function a constant an append adds names
}

// onLoadDocument decodes the stored state into the room.
func (s *Service) onLoadDocument(live *crdt.Doc, state []byte) error {
	return crdt.ApplyUpdateV1(live, state, nil) // allowed: an apply in a method a row written by position names
}

// storedHistoryHolds folds a stored history into a document of its own.
func storedHistoryHolds(state []byte) error {
	return crdt.ApplyUpdateV1(crdt.NewDoc(), state, nil) // allowed: a function NonRoomCommitSites names, which commits into a document no room's
}

// structsAfter counts a write on a copy of the room.
func (s *Service) structsAfter(copied *crdt.Doc) error {
	return copied.ApplyGuardedUpdateV1(nil) // allowed: a method NonRoomCommitSites names
}

// warmLiveDocument loads the room and commits nothing.
func (s *Service) warmLiveDocument(ctx context.Context, room string) error {
	return s.srv.Apply(ctx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {}) // allowed: a listed Server.Apply whose callback leaves its transaction as _ and calls nothing
}

// docTree reads the room's state.
func (s *Service) docTree(ctx context.Context, room string) (int, error) {
	var size int
	err := s.srv.Apply(ctx, room, func(*crdt.Doc, func(func(*crdt.Transaction))) { // allowed: a listed Server.Apply whose callback leaves its parameters unnamed and calls no commit call and no writer
		size = len(crdt.EncodeStateAsUpdateV1(nil, nil))
	})
	return size, err
}

// take reads the settlement's room through a callback that names its transaction.
func (r *settlement) take(ctx context.Context, s *Service, room string) error {
	return s.srv.Apply(ctx, room, func(live *crdt.Doc, transact func(func(*crdt.Transaction))) { // want `^livecommits: the call of srv\.Apply in settlement\.take is listed as one that commits nothing \(livecommits\.CommitNothingApplies\), but its callback names its transaction parameter "transact": drop it from that list, and add a row of TestEveryCommitIntoALiveRoomIsClassifiedOnce that drives settlement\.take and name it in the row's exercises$`
		_, _ = live, transact
	})
}

// VerifyMark commits from inside a listed callback.
func (s *Service) VerifyMark(ctx context.Context, room string) error {
	return s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) { // want `^livecommits: the call of srv\.Apply in Service\.VerifyMark is listed as one that commits nothing \(livecommits\.CommitNothingApplies\), but its callback calls Transact:`
		live.Transact(func(*crdt.Transaction) {}) // want `^livecommits: the call of Transact in Service\.VerifyMark maps to no row`
	})
}

// captureLiveTextAndAuthors calls a writer from inside a listed callback.
func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string) error {
	return s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) { // want `^livecommits: the call of srv\.Apply in Service\.captureLiveTextAndAuthors is listed as one that commits nothing \(livecommits\.CommitNothingApplies\), but its callback calls the writer publishLiveWrite:`
		_ = s.publishLiveWrite(live, nil)
	})
}

// closeRoomInstance hands Server.Apply a callback that is no function literal.
func (s *Service) closeRoomInstance(ctx context.Context, room string) error {
	return s.srv.Apply(ctx, room, s.callback) // want `^livecommits: the call of srv\.Apply in Service\.closeRoomInstance is listed as one that commits nothing \(livecommits\.CommitNothingApplies\), but its callback is no function literal the rule can read:`
}

// retireSettlementRoom calls an Apply of a field srv with no callback.
func (s *Service) retireSettlementRoom(ctx context.Context, room string) error {
	return s.retiring.srv.Apply(ctx, room) // want `^livecommits: the call of srv\.Apply in Service\.retireSettlementRoom is listed as one that commits nothing \(livecommits\.CommitNothingApplies\), but its callback is no argument the rule can read:`
}

// dropLogBase commits empty transactions to drop the log's base.
func (r *roomRendering) dropLogBase(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {})   // allowed: a listed transaction whose callback is empty and leaves its parameter unnamed
	live.Transact(func(_ *crdt.Transaction) {}) // allowed: a listed transaction whose callback is empty and names its parameter _
	live.Transact(func(txn *crdt.Transaction) { // want `^livecommits: the call of Transact in roomRendering\.dropLogBase is listed as one that commits nothing \(livecommits\.CommitNothingTransactions\), but its callback names its transaction parameter "txn":`
	})
	live.Transact(func(*crdt.Transaction) { r.count++ }) // want `^livecommits: the call of Transact in roomRendering\.dropLogBase is listed as one that commits nothing \(livecommits\.CommitNothingTransactions\), but its callback body is not empty:`
	live.Transact(r.fn)                                  // want `^livecommits: the call of Transact in roomRendering\.dropLogBase is listed as one that commits nothing \(livecommits\.CommitNothingTransactions\), but its callback is no function literal the rule can read:`
	live.TransactContext()                               // want `^livecommits: the call of TransactContext in roomRendering\.dropLogBase is listed as one that commits nothing \(livecommits\.CommitNothingTransactions\), but its callback is no argument the rule can read:`
}

// plantedLiveCommit is the planted writer into a room, which no row drives.
func plantedLiveCommit(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {}) // want `^livecommits: the call of Transact in plantedLiveCommit maps to no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce, no listed document that is no room's and no listed call that commits nothing: add a row that drives plantedLiveCommit into a live room and name it in the row's exercises, or, where it commits into a document that is no room's, name it in livecommits\.NonRoomCommitSites with that document$`
}

// plantedApply hands Server.Apply an empty callback, and no list names it.
func (s *Service) plantedApply(ctx context.Context, room string) error {
	return s.srv.Apply(ctx, room, func(*crdt.Doc, func(func(*crdt.Transaction))) {}) // want `^livecommits: the call of srv\.Apply in Service\.plantedApply maps to no row`
}

// plantedRepair calls a writer by its bare name.
func plantedRepair(live *crdt.Doc) {
	rewriteLive(live) // want `^livecommits: the call of rewriteLive in plantedRepair maps to no row`
}

// plantedCapture calls a writer as a method.
func (s *Service) plantedCapture(live *crdt.Doc) error {
	return s.applyCaptured(live, nil) // want `^livecommits: the call of applyCaptured in Service\.plantedCapture maps to no row`
}

// plantedWriters calls each other writer outside every function a row exercises.
func (s *Service) plantedWriters(live *crdt.Doc) {
	_ = s.applySuppressed(live, nil)                  // want `^livecommits: the call of applySuppressed in Service\.plantedWriters maps to no row`
	_ = s.applyRemoteBatch(live, nil)                 // want `^livecommits: the call of applyRemoteBatch in Service\.plantedWriters maps to no row`
	_ = s.publishLiveUpdate(live, nil)                // want `^livecommits: the call of publishLiveUpdate in Service\.plantedWriters maps to no row`
	rewriteLiveWith(live, func(*crdt.Transaction) {}) // want `^livecommits: the call of rewriteLiveWith in Service\.plantedWriters maps to no row`
}

// plantedGuarded restores guarded structs into the room.
func plantedGuarded(live *crdt.Doc) error {
	return live.ApplyGuardedUpdateV1(nil) // want `^livecommits: the call of ApplyGuardedUpdateV1 in plantedGuarded maps to no row`
}

// plantedDecode applies updates through crdt.
func plantedDecode(state []byte) error {
	_ = crdt.ApplyUpdateV2(crdt.NewDoc(), state, nil)    // want `^livecommits: the call of crdt\.ApplyUpdateV2 in plantedDecode maps to no row`
	return crdt.ApplyUpdateV1(crdt.NewDoc(), state, nil) // want `^livecommits: the call of crdt\.ApplyUpdateV1 in plantedDecode maps to no row`
}

// plantedTransactions commits through the other transactions.
func plantedTransactions(live *crdt.Doc) {
	_ = live.TransactE(func(*crdt.Transaction) error { return nil })        // want `^livecommits: the call of TransactE in plantedTransactions maps to no row`
	_ = live.TransactContextE(func(*crdt.Transaction) error { return nil }) // want `^livecommits: the call of TransactContextE in plantedTransactions maps to no row`
	live.TransactContext(func(*crdt.Transaction) {})                        // want `^livecommits: the call of TransactContext in plantedTransactions maps to no row`
}

// plantedLater commits from a function literal, keyed by the function that holds it.
func plantedLater(live *crdt.Doc) func() {
	return func() {
		live.Transact(func(*crdt.Transaction) {}) // want `^livecommits: the call of Transact in plantedLater maps to no row`
	}
}

// plantedAtLoad commits outside every function.
var plantedAtLoad = crdt.ApplyUpdateV1(crdt.NewDoc(), nil, nil) // want `^livecommits: the call of crdt\.ApplyUpdateV1 in package scope maps to no row`

// strayWrite is named only by a row literal that liveCommitRows does not return.
func (s *Service) strayWrite(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {}) // want `^livecommits: the call of Transact in Service\.strayWrite maps to no row`
}

// computed is named only by a row whose exercises the rule cannot read.
func (s *Service) computed(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {}) // want `^livecommits: the call of Transact in Service\.computed maps to no row`
}

// otherApply calls Apply on a field that is not srv and on a variable srv, crdt's encoder, and an
// ApplyUpdate selected on another name than crdt.
func (s *Service) otherApply(ctx context.Context, live *crdt.Doc, room string, presence *awareness) error {
	_ = crdt.EncodeStateAsUpdateV1(live, nil) // allowed: a function of crdt whose name does not start ApplyUpdate
	_ = presence.ApplyUpdate(nil, nil)        // allowed: an ApplyUpdate selected on another name than crdt
	_ = s.publishLiveWrite(live, nil)         // allowed: a writer a row exercises, called outside a listed callback
	srv := s.srv
	_ = srv.Apply(ctx, room, func(*crdt.Doc, func(func(*crdt.Transaction))) {})        // allowed: an Apply selected on a variable srv, which is no field
	return s.other.Apply(ctx, room, func(*crdt.Doc, func(func(*crdt.Transaction))) {}) // allowed: an Apply selected on a field that is not srv
}
