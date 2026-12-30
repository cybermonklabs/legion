package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

func rowOf(sessionID string) func(value []byte) bool {
	return func(value []byte) bool {
		_, err := boundInterest(sessionID, value)
		return err == nil
	}
}

func (r *Registry) deleteInterestAt(ctx context.Context, sessionID string, revision uint64, layout kvchunk.Layout, sent kvchunk.Sent) (bool, error) {
	if revision == 0 {
		return false, nil
	}
	kv, epoch := r.watcher.Handle()
	_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
		return struct{}{}, kv.CountingSends(sent).DeleteWithin(ctx, sessionID, jetstream.LastRevision(revision))
	})
	if !answered {
		return false, fmt.Errorf("delete %s's interest record at revision %d: %w", sessionID, revision, err)
	}
	if bus.IsCASConflict(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	r.deleteChunks(ctx, kv, sessionID, layout, sent)
	r.reconcileDeleted(ctx, kv, epoch, sessionID, revision)
	return true, nil
}

func (r *Registry) reconcileDeleted(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, revision uint64) {
	newestCtx, cancel := clock.WithShownTimeout(r.timerClock(), ctx, bus.RequestTimeout)
	newest, err := kv.NewestFromLeader(newestCtx, sessionID)
	cancel()
	r.mu.Lock()
	var latest kvwatch.Entry
	if err == nil {
		latest = kvwatch.LegacyEntry(newest)
		if latest.Op == kvwatch.OpPut && latest.Revision <= r.cache.FenceFor(epoch, sessionID) {
			r.mu.Unlock()
			return
		}
	}
	if err != nil || (latest.Op == kvwatch.OpPut && kvchunk.IsManifest(latest.Value)) {
		r.cache.Evict(r.watcher, epoch, sessionID, revision+1)
		r.mu.Unlock()
		return
	}
	_, malformed := r.cache.Apply(r.watcher, epoch, latest)
	r.mu.Unlock()
	if malformed != nil {
		r.logger().Warn("registry cache evicted malformed value",
			slog.String("key", latest.Key),
			slog.Uint64("revision", latest.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

func (r *Registry) Upsert(item Interest, topics []string) (Interest, error) {
	return r.UpsertWithin(context.Background(), item, topics, nil)
}

func (r *Registry) UpsertWithin(ctx context.Context, item Interest, topics []string, sent kvchunk.Sent) (Interest, error) {
	plan, err := r.PlanInterest(ctx, item.SessionID, topics)
	for attempt := 1; ; attempt++ {
		if err != nil {
			return Interest{}, err
		}
		var row Interest
		row, _, err = r.UpsertPlanned(ctx, item, plan, sent)
		if !errors.Is(err, ErrInterestPlanConflict) {
			return row, err
		}
		if attempt == interestWriteAttempts {
			return Interest{}, fmt.Errorf("store %s's interest row: %w after %d plans", item.SessionID, err, interestWriteAttempts)
		}
		plan, err = r.PlanInterestAfterConflict(ctx, item.SessionID, topics)
	}
}

func (r *Registry) mergeStoredRow(ctx context.Context, item Interest, topics []string, sent kvchunk.Sent) (Interest, error) {
	for attempt := range interestWriteAttempts {
		read := readBucket
		if attempt > 0 {
			read = readLeader
		}
		cur, revision, getErr := r.getLatest(ctx, item.SessionID, read)
		absent := errors.Is(getErr, nats.ErrKeyNotFound)
		if absent && read != readLeader {
			continue
		}
		if absent || errors.Is(getErr, ErrMalformedInterest) {
			row := "absent"
			if !absent {
				row = "undecodable"
			}
			r.logger().Warn("registry merged no topic into a session's interest row it holds none of or cannot decode; only the session's registration writes that row",
				slog.String("session_id", item.SessionID),
				slog.String("row", row),
				slog.Any("topics", topics),
			)
			return Interest{SessionID: item.SessionID, MachineID: item.MachineID, Topics: []string{}}, nil
		}
		roles, err := r.controllerLaneRoles(ctx, item.SessionID, cur.Topics, item.Topics, topics)
		if err != nil {
			return Interest{}, err
		}
		row, _, stored, err := r.writeRowAt(ctx, cur, revision, getErr, item, InterestPlan{Roles: roles, Topics: topics}, sent)
		if err != nil {
			return Interest{}, err
		}
		if !stored {
			continue
		}
		return row, nil
	}
	return Interest{}, fmt.Errorf("merge topics into %s's interest record: %w after %d attempts",
		item.SessionID, ErrInterestTopicsNotMerged, interestWriteAttempts)
}

func (r *Registry) PlanInterest(ctx context.Context, sessionID string, requested []string) (InterestPlan, error) {
	return r.planInterest(ctx, sessionID, slices.Clone(requested), readCache)
}

func (r *Registry) PlanInterestAfterConflict(ctx context.Context, sessionID string, requested []string) (InterestPlan, error) {
	return r.planInterest(ctx, sessionID, slices.Clone(requested), readLeader)
}

// PlanOrderedInterest is PlanInterest for a registration at interest order order
// (listenerwire.SubscribeRequest.InterestOrder; 0 for none). A registration that carries an order
// is planned from a read of the row from the bucket stream's leader, as PlanInterestAfterConflict
// plans, so the order it is judged against (InterestPlan.Order, SupersededOrder) is the newest the
// row applied, and UpsertPlanned reads the leader too: the registry's copy, or a direct get that
// stands one write behind, can answer the row from before a newer call, and a heartbeat skip
// decided on that row writes nothing for a compare-and-swap to refuse. One with no order is planned
// as PlanInterest plans it.
func (r *Registry) PlanOrderedInterest(ctx context.Context, sessionID string, requested []string, order uint64) (InterestPlan, error) {
	read := readCache
	if order > 0 {
		read = readLeader
	}
	return r.planInterest(ctx, sessionID, slices.Clone(requested), read)
}

// InterestDecision is the read of a session's interest row from the bucket stream's leader that
// decides a registration carrying an interest order (DecideInterest): its order check is made on
// it, and its first plan is made from it (PlanDecided), so the plan's compare-and-swap refuses any
// write that landed since the read.
type InterestDecision struct {
	Interest Interest
	Revision uint64
}

// DecideInterest reads sessionID's interest row from the bucket stream's leader. A key that holds
// no row, and a row this build cannot decode, are answered as the zero row at the revision read;
// any other failure is the error.
func (r *Registry) DecideInterest(ctx context.Context, sessionID string) (InterestDecision, error) {
	cur, revision, err := r.getLatest(ctx, sessionID, readLeader)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
		return InterestDecision{}, err
	}
	return InterestDecision{Interest: cur.Interest, Revision: revision}, nil
}

// PlanDecided is PlanOrderedInterest for a registration carrying an interest order, made from its
// decision read rather than a read of its own.
func (r *Registry) PlanDecided(ctx context.Context, sessionID string, requested []string, decision InterestDecision) (InterestPlan, error) {
	return r.planFrom(ctx, sessionID, slices.Clone(requested), decision.Interest, decision.Revision, readLeader)
}

func (r *Registry) planInterest(ctx context.Context, sessionID string, requested []string, read interestRead) (InterestPlan, error) {
	cur, revision, err := r.getLatest(ctx, sessionID, read)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
		return InterestPlan{}, err
	}
	return r.planFrom(ctx, sessionID, requested, cur.Interest, revision, read)
}

func (r *Registry) planFrom(ctx context.Context, sessionID string, requested []string, cur Interest, revision uint64, read interestRead) (InterestPlan, error) {
	roles, err := r.controllerLaneRoles(ctx, sessionID, cur.Topics, requested)
	if err != nil {
		return InterestPlan{}, err
	}
	return InterestPlan{
		Roles:      roles,
		Topics:     MergedTopics(sessionID, roles, cur.Topics, requested),
		Revision:   revision,
		WasStopped: cur.Stopped,
		Order:      cur.InterestOrder,
		read:       read,
	}, nil
}

// ErrInterestPlanConflict is a write whose interest row was rewritten under the plan it was made
// for: another writer stored the row between the plan and the write, so the compare-and-swap
// found a revision that is not the plan's. The registration route plans again
// (PlanInterestAfterConflict), filters the session's consumer on the new plan and writes again,
// registrationPlanAttempts times at most (cmd/listener); past that the listener answers the
// bus-unavailable 503 and the plugin's next heartbeat registers again. UpsertWithin plans again
// without a filter, interestWriteAttempts times at most, and then returns this error.
// Nothing is stored for a refused write, so the row keeps whatever the write that won it holds.
var ErrInterestPlanConflict = errors.New("the interest record changed under the plan of this registration")

// UpsertPlanned writes the interest row a registration's plan decided (PlanInterest), stamped with
// the registry's clock, under the roles that decided it rather than reading the session's roles
// again, and returns the row as it now stands. It is the one write that creates a session's row,
// or replaces one this build cannot decode, which the registry logs at WARN naming the session.
//
// A full registration usually re-sends the topics its session's row holds, so it returns the
// current row without writing when the encoding of the merged row equals that of the row it read,
// apart from UpdatedAt, and the row is younger than InterestRefreshAge (interestRow), as a role
// claim's merge does (mergeStoredRow). An unchanged row is thus rewritten at most once per
// InterestRefreshAge by these writes, and by no heartbeat that changes nothing: such a heartbeat
// takes the listener's unchanged path, which writes no row, so a live row's UpdatedAt lags the
// session's last heartbeat with no bound while the session changes nothing. Reap counts a row's
// age from the later of its UpdatedAt and the session's last heartbeat, so that lag never shortens
// a paused session's grace where the listener knows the heartbeat, and where it knows none Reap
// stops a row with subscriptions to keep rather than delete it. The session row
// (session.SessionRegistry.Put) is written on every heartbeat: its bucket's MaxAge is the liveness
// clock, and NATS connect notices ($SYS) are not available to replace it.
//
// The write is one compare-and-swap at the revision the plan read (putInterestAt), because
// seconds pass between the plan and this call - the listener's registration route creates or
// re-filters the session's consumer in between - and an unsubscribe landing in that window would
// otherwise be undone: the plan merged the row as it stood, so writing it back puts every topic
// the unsubscribe removed into the row again, and the row only ever grows from there. A refused
// write is ErrInterestPlanConflict and stores nothing. Planning again is the caller's, not this
// call's: the filter of the session's consumer is built from the plan, so a plan made here would
// store a row the filter was never set for, and the two would name different sets until the
// session's next heartbeat (InterestPlan, cmd/listener's subscribeHandler).
//
// The row it merges and judges is read from the bucket, and a bucket that answers a revision
// that is not the plan's is ErrInterestPlanConflict before anything is written: that row is one
// no plan of this registration merged and no filter of it was set for, and reading the cache
// here would hide it. The skip a heartbeat takes (interestRow) is why the read cannot wait for
// the compare-and-swap to catch it: a skip decided against a cached row stores nothing, so the
// swap that would have refused it never runs, and the registration is answered 200 from a row
// the bucket does not hold. What is left open is the window between this read and the write or
// the skip, which is one call wide rather than the seconds the consumer call takes: a row
// stored inside it refuses the write, and the skip inside it answers from the row that moved.
// A preliminary read that did not answer is returned as it is, as PlanInterest returns it, and
// is never judged as a revision, while a missing row (nats.ErrKeyNotFound) and an undecodable
// row (ErrMalformedInterest) are compared at their revisions. The read is from the bucket stream's
// leader where the plan was made from it or item carries an interest order: a direct get that
// stands one write behind the leader would match the revision of a plan made from a copy that
// lags as well, and a skip decided on that row writes nothing for a compare-and-swap to refuse, so
// an order below the leader's would be answered as applied.
//
// It answers the row the session's record now holds and the revision the bucket holds it at: the
// one the write landed at, or, for a row the heartbeat skip left alone, the one the read found it
// at. sent is the series the caller counts this call's bucket writes on, nil for none: each chunk,
// head and delete of a replaced chunk the write sends, a refused head included, counted as it is
// sent (putInterestAt, kvchunk.Write); a skip sends nothing.
func (r *Registry) UpsertPlanned(ctx context.Context, item Interest, plan InterestPlan, sent kvchunk.Sent) (Interest, uint64, error) {
	read := readBucket
	if plan.read == readLeader || item.InterestOrder > 0 {
		read = readLeader
	}
	cur, revision, getErr := r.getLatest(ctx, item.SessionID, read)
	if getErr != nil && !errors.Is(getErr, nats.ErrKeyNotFound) && !errors.Is(getErr, ErrMalformedInterest) {
		return Interest{}, 0, getErr
	}
	if revision != plan.Revision {
		return Interest{}, 0, fmt.Errorf("write %s's interest record: %w", item.SessionID, ErrInterestPlanConflict)
	}
	row, stands, stored, err := r.writeRowAt(ctx, cur, revision, getErr, item, plan, sent)
	if err != nil {
		return Interest{}, 0, err
	}
	if !stored {
		return Interest{}, 0, fmt.Errorf("write %s's interest record: %w", item.SessionID, ErrInterestPlanConflict)
	}
	return row, stands, nil
}

func (r *Registry) writeRowAt(ctx context.Context, cur storedRow, revision uint64, getErr error, item Interest, plan InterestPlan, sent kvchunk.Sent) (Interest, uint64, bool, error) {
	merged, buf, unchanged, err := r.interestRow(cur.Interest, getErr, item, plan)
	if err != nil {
		return Interest{}, 0, false, err
	}
	if unchanged {
		return cur.Interest, revision, true, nil
	}
	written, epoch, err := r.putInterestAt(ctx, item.SessionID, merged, buf, revision, cur.layout, sent)
	if err != nil {
		return Interest{}, 0, false, err
	}
	if !written.Stored {
		return Interest{}, 0, false, nil
	}
	r.recordInterest(storedRow{Interest: merged, layout: written.Layout}, written.Revision, epoch, getErr)
	return merged, written.Revision, true, nil
}

func (r *Registry) interestRow(cur Interest, getErr error, item Interest, plan InterestPlan) (merged Interest, buf []byte, unchanged bool, err error) {
	now := r.now().UnixMilli()
	merged, err = mergeForUpsert(cur, getErr, item, now, plan)
	if err != nil {
		return Interest{}, nil, false, err
	}
	buf, err = encodeInterest(merged)
	if err != nil {
		return Interest{}, nil, false, err
	}
	if getErr == nil && now-cur.UpdatedAt < InterestRefreshAge.Milliseconds() {
		stored := cur
		stored.UpdatedAt = merged.UpdatedAt
		encoded, err := encodeInterest(stored)
		if err != nil {
			return Interest{}, nil, false, err
		}
		if bytes.Equal(buf, encoded) {
			return merged, buf, true, nil
		}
	}
	return merged, buf, false, nil
}

func (r *Registry) recordInterest(stored storedRow, revision, epoch uint64, getErr error) {
	r.mu.Lock()
	r.cache.Put(r.watcher, epoch, stored.SessionID, stored, revision)
	r.mu.Unlock()
	if errors.Is(getErr, ErrMalformedInterest) {
		r.logger().Warn("registry replaced an interest record it cannot decode",
			slog.String("session_id", stored.SessionID),
			slog.Uint64("revision", revision),
			slog.Any("topics", stored.Topics),
		)
	}
}

// mergeForUpsert computes the Interest to persist by reconciling the requested
// item/topics with the current cached/durable state returned by r.Get.
//
// Critical invariant: a transient KV error (anything other than ErrKeyNotFound or ErrMalformedInterest)
// MUST be returned so the caller refuses to overwrite durable state with the
// partial heartbeat payload.
//
// ErrKeyNotFound is the genuinely-new-session case — proceed with the passed-in
// item and topics. ErrMalformedInterest is merged the same way: the record answered, so this is
// not the transient case, its topics are ones this build never routed (the cache holds no record
// it cannot decode), and the session's own subscribe is the authority on its record. A record
// naming another session than its key is one of these (ErrInterestUnbound): its topics are another
// session's, or a JetStream answer's, and none of them is merged.
//
// The merged row names the requesting session on every branch: the key it is written under
// (writeRowAt), whatever the stored row named.
//
// The merged row keeps no topic reaching a private stream subject that is not the session's own,
// and holds them sorted (MergedTopics): a row stored before the listener refused such a topic is
// cleaned at the session's next registration. plan is the topics to merge in and the roles the
// session holds (controllerLaneRoles), which decide the one private subject a session registers
// beside its own agent subject: the controller notice lane of the project whose controller role
// it holds. The topics are merged into the row the write read, never into the plan's copy of
// it, so a topic the bucket's row holds and a stale cache lacked is kept. The listener's
// registration route filters the session's consumer on the row this merge produces, having
// planned it with these same roles (PlanInterest), and plans again when the row it stored is not
// the one it filtered on. plan's Withheld topics are taken out of the row the write read before
// the merge: a caller that holds a session to a rule of its own (cmd/listener's edge hold) takes
// a stored topic out of the row that way. The row keeps none of the plan's LeftOut either, the
// topics that route keeps out of the row because the session's consumer filter leaves them out
// (InterestPlan.LeftOut), so a row an earlier build stored with one is cleaned by the same write.
//
// The machine id and the directory are the requesting registration's, and the stored row is the
// fallback for whichever of the two the request leaves empty. A session that registers again
// through another listener therefore moves its row to that listener, and every reader of the row
// - the fan-out index (subjectIndex.set, which moves the session's subjects to the new root),
// Registry.Match, the durable path's ownership check and the sender stamp of a message the
// session sends (cmd/listener's senderStamp) - names the listener the session is registered
// through now. A request that names no machine or no directory says nothing about where the
// session runs, so for it the stored value stands: a role claim carries a machine and no directory
// (SetRoleWithPrevious), and claiming a role must not clear the row's Cwd.
//
// A stopped row (Interest.Stopped) is merged into as any other, so a session that resumes gets
// its subscriptions back without naming them. The row names the listener the write came
// through again and clears the mark, since a session that registers or claims is no longer stopped.
func mergeForUpsert(cur Interest, getErr error, item Interest, now int64, plan InterestPlan) (Interest, error) {
	if getErr != nil && !errors.Is(getErr, nats.ErrKeyNotFound) && !errors.Is(getErr, ErrMalformedInterest) {
		return Interest{}, getErr
	}
	requested := item
	if getErr == nil {
		item = cur
		item.InterestOrder = max(cur.InterestOrder, requested.InterestOrder)
	}
	item.MachineID = first(requested.MachineID, cur.MachineID)
	item.Dir = first(requested.Dir, cur.Dir)
	item.UpdatedAt = now
	item.Stopped = false
	item.SessionID = requested.SessionID
	stored := item.Topics
	if len(plan.Withheld) > 0 {
		stored = slices.DeleteFunc(slices.Clone(stored), func(topic string) bool { return slices.Contains(plan.Withheld, topic) })
	}
	item.Topics = MergedTopics(requested.SessionID, plan.Roles, stored, plan.Topics)
	if len(plan.LeftOut) > 0 {
		item.Topics = slices.DeleteFunc(item.Topics, func(topic string) bool { return slices.Contains(plan.LeftOut, topic) })
	}
	return item, nil
}

func (r *Registry) controllerLaneRoles(ctx context.Context, sessionID string, topics ...[]string) ([]string, error) {
	holders, err := r.ReadLaneHolders(ctx, topics...)
	if err != nil {
		return nil, fmt.Errorf("decide whether %s holds a controller notice lane: %w", sessionID, err)
	}
	return holders.heldBy(sessionID), nil
}

type LaneHolders map[string]string

func (r *Registry) ReadLaneHolders(ctx context.Context, topics ...[]string) (LaneHolders, error) {
	if !slices.ContainsFunc(topics, bus.NamesControllerNoticeLane) {
		return nil, nil
	}
	holders := LaneHolders{}
	for _, set := range topics {
		for _, topic := range set {
			role, lane := bus.ControllerNoticeRole(topic)
			if _, weighed := holders[role]; !lane || weighed {
				continue
			}
			claim, err := r.roleClaimFromLeader(ctx, role)
			switch {
			case errors.Is(err, ErrMalformedRoleClaim), errors.Is(err, bus.ErrRefused):
				holders[role] = ""
			case err != nil:
				return nil, err
			case claim.Revision == 0:
				holders[role] = ""
			default:
				holders[role] = claim.HolderSessionID
			}
		}
	}
	return holders, nil
}

func (r *Registry) roleClaimFromLeader(ctx context.Context, role string) (RoleClaim, error) {
	roles := r.roles()
	read := roles.GetFromLeader
	if reader, answers := roles.Legacy().(leaderReader); answers {
		read = reader.GetFromLeader
	}
	entry, answered, err := bus.BoundedOn(ctx, roles, func() (nats.KeyValueEntry, error) { return read(ctx, role) })
	if !answered {
		return RoleClaim{}, fmt.Errorf("read role %s's claim from the bucket's stream leader: %w", DiagnosticName(role), err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return RoleClaim{}, nil
	}
	if err != nil {
		return RoleClaim{}, fmt.Errorf("read role %s's claim from the bucket's stream leader: %w", DiagnosticName(role), err)
	}
	claim, err := DecodeRoleClaim(entry.Value())
	if err != nil {
		return RoleClaim{}, err
	}
	claim.Revision = entry.Revision()
	return claim, nil
}

type leaderReader interface {
	GetFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error)
}

func (h LaneHolders) heldBy(sessionID string) []string {
	var held []string
	for role, holder := range h {
		if holder != "" && holder == sessionID {
			held = append(held, role)
		}
	}
	slices.Sort(held)
	return held
}

func (h LaneHolders) Keeps(sessionID, topic string) bool {
	return !bus.ReachesPrivateStreamSubject(sessionID, topic, h.heldBy(sessionID))
}

func (r *Registry) Remove(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority, sent kvchunk.Sent) (InterestRemoval, error) {
	return r.RemoveOrdered(ctx, sessionID, topics, 0, release, sent)
}

// RemoveOrdered is Remove for an unsubscribe that carries an interest order
// (listenerwire.UnsubscribeRequest.InterestOrder; 0 for none). A request below the order the
// session's row stores is refused with an *InterestOrderSuperseded and changes nothing: it is
// judged on a read of the row from the bucket stream's leader (bus.KeyValue.ReadFromLeader), which
// no copy one write behind answers as it can a direct get. At that read it also reads, from the
// role bucket stream's leader, the claim of each role it may release (the lanes it names, or every
// role of the session where it names no topic), and it releases from those reads alone. A request
// that names a role lane, or names no topic, then stores its order in a compare-and-swap that
// changes the order alone, which decides it before any role claim is released; a request that
// names no lane is decided by its removal's own compare-and-swap. Its release deletes or marks a
// claim only at the revision it read, or where a numbered registration recorded on the claim's
// grant and current renewal an order no higher than this request's (RoleClaim.RecordedOrder), and
// never where the claim records a higher one, so a claim a newer registration relies on stands. Each
// compare-and-swap of the removal is made over a read of the leader's row, never the registry's
// copy, which can still hold a row the bucket lost; a removal that finds a higher order stored is
// refused as superseded, and so is a request whose named lanes all stand where the leader's row
// then stores a higher order. The removal stores the larger of the two orders. A read that fails
// ends the request with its error before any release, as a refusal does, while a key that holds
// no row and a row this build cannot decode store no order and refuse nothing.
func (r *Registry) RemoveOrdered(ctx context.Context, sessionID string, topics []string, order uint64, release RoleReleaseAuthority, sent kvchunk.Sent) (InterestRemoval, error) {
	if kvchunk.IsChunkKey(sessionID) {
		return InterestRemoval{}, kvchunk.ReservedKey(sessionID)
	}
	var record Interest
	if len(topics) == 0 || order > 0 {
		read := readBucket
		if order > 0 {
			read = readLeader
		}
		var err error
		record, _, err = r.getWithRevision(ctx, sessionID, read)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
			return InterestRemoval{}, err
		}
		if refused := SupersededOrder(sessionID, record.InterestOrder, order); refused != nil {
			return InterestRemoval{}, refused
		}
	}
	release.order = order
	if order > 0 {
		claims, err := r.unsubscribeClaims(ctx, sessionID, topics, record.Topics)
		if err != nil {
			return InterestRemoval{}, err
		}
		release.claims = claims
	}
	namesLane := slices.ContainsFunc(topics, func(topic string) bool {
		_, lane := roleOfTopic(topic)
		return lane
	})
	if order > 0 && (len(topics) == 0 || namesLane) {
		if err := r.raiseStoredOrder(ctx, sessionID, order, sent); err != nil {
			return InterestRemoval{}, err
		}
	}
	if len(topics) == 0 {
		weighed, superseded, err := r.releaseAllRoleClaims(ctx, sessionID, record.Topics, release)
		if err != nil {
			return InterestRemoval{}, err
		}
		if err := r.deregisterInterests(ctx, sessionID, record.Topics, weighed, superseded, order, sent); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return InterestRemoval{}, err
		}
		return InterestRemoval{Superseded: superseded}, nil
	}
	release.handsBack = release.ClientInstanceID == "" && !release.Force
	kept, superseded, err := r.releaseRoleClaims(ctx, sessionID, topics, release)
	if err != nil {
		return InterestRemoval{}, err
	}
	removed := topicsExcept(topics, kept)
	if len(removed) == 0 {
		if order > 0 {
			if err := r.supersededAtLeader(ctx, sessionID, order); err != nil {
				return InterestRemoval{}, err
			}
		}
		return InterestRemoval{Removed: removed, Superseded: superseded}, nil
	}
	var others []string
	if order > 0 {
		others = otherFormsIn(record.Topics, removed)
	} else {
		others = r.otherFormsHeld(ctx, sessionID, removed)
	}
	err = r.removeInterestTopics(ctx, sessionID, removed, order, sent)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return InterestRemoval{Superseded: superseded}, nil
	}
	if err != nil {
		return InterestRemoval{}, err
	}
	return InterestRemoval{Removed: slices.Concat(removed, others), Superseded: superseded}, nil
}

type InterestRemoval struct {
	Removed    []string
	Superseded []string
}

func (r *Registry) deregisterInterests(ctx context.Context, sessionID string, topics, weighed, superseded []string, order uint64, sent kvchunk.Sent) error {
	keep := func(topic string) bool {
		role, ok := roleOfTopic(topic)
		return ok && (slices.Contains(superseded, role) || !slices.Contains(weighed, role))
	}
	if !slices.ContainsFunc(topics, keep) {
		return r.removeInterestTopics(ctx, sessionID, nil, order, sent)
	}
	return r.removeInterestTopicsExcept(ctx, sessionID, keep, order, sent)
}

func (r *Registry) otherFormsHeld(ctx context.Context, sessionID string, topics []string) []string {
	record, _, err := r.getWithRevision(ctx, sessionID, readCache)
	if err != nil {
		return nil
	}
	return otherFormsIn(record.Topics, topics)
}

func otherFormsIn(stored, topics []string) []string {
	interests := make(map[string]bool, len(topics))
	for _, topic := range topics {
		interests[oneInterest(topic)] = true
	}
	var others []string
	for _, topic := range stored {
		if interests[oneInterest(topic)] && !slices.Contains(topics, topic) {
			others = append(others, topic)
		}
	}
	return others
}

func topicsExcept(topics, kept []string) []string {
	if len(kept) == 0 {
		return topics
	}
	removed := make([]string, 0, len(topics)-len(kept))
	for _, topic := range topics {
		if !slices.Contains(kept, topic) {
			removed = append(removed, topic)
		}
	}
	return removed
}

const interestWriteAttempts = 3

var ErrInterestTopicsNotRemoved = errors.New("the interest record changed under every attempt to remove topics from it")

var ErrInterestTopicsNotMerged = errors.New("the interest record changed under every attempt to merge topics into it")

func removalRead(attempt int, order uint64) interestRead {
	if attempt > 0 || order > 0 {
		return readLeader
	}
	return readCache
}

func (r *Registry) removeInterestTopics(ctx context.Context, sessionID string, topics []string, order uint64, sent kvchunk.Sent) error {
	for attempt := range interestWriteAttempts {
		from := removalRead(attempt, order)
		read, revision, err := r.readRow(ctx, sessionID, from)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound) && from != readLeader:
			continue
		case err == nil && from == readCache && revision == 0:
			continue
		case errors.Is(err, ErrMalformedInterest) && len(topics) == 0:
			deleted, err := r.deleteInterestAt(ctx, sessionID, revision, read.layout, sent)
			if err != nil || deleted {
				return err
			}
			continue
		case errors.Is(err, ErrMalformedInterest):
			r.logger().Warn("registry left an interest record it cannot decode unchanged",
				slog.String("session_id", sessionID),
				slog.Any("topics", topics),
			)
			return nil
		case err != nil:
			return err
		}
		if done, err := r.writeRemovedRow(ctx, sessionID, Remove(read.Interest, topics), order, revision, read.layout, sent); err != nil || done {
			return err
		}
	}
	return fmt.Errorf("remove topics from %s's interest record: %w after %d attempts",
		sessionID, ErrInterestTopicsNotRemoved, interestWriteAttempts)
}

func (r *Registry) removeInterestTopicsExcept(ctx context.Context, sessionID string, keep func(topic string) bool, order uint64, sent kvchunk.Sent) error {
	for attempt := range interestWriteAttempts {
		from := removalRead(attempt, order)
		read, revision, err := r.readRow(ctx, sessionID, from)
		ends := errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest)
		kept := []string{}
		switch {
		case ends:
		case err != nil:
			return err
		case from == readCache && revision == 0:
			continue
		case slices.ContainsFunc(read.Topics, keep):
			kept = slices.DeleteFunc(slices.Clone(read.Topics), func(topic string) bool { return !keep(topic) })
			ends = len(kept) == len(read.Topics)
		}
		if ends {
			switch {
			case from != readLeader:
				continue
			case errors.Is(err, ErrMalformedInterest):
				r.logger().Warn("registry left an interest record it cannot decode unchanged", slog.String("session_id", sessionID))
				return nil
			case err == nil:
				if done, err := r.writeRaisedOrder(ctx, sessionID, read, order, revision, sent); err != nil || done {
					return err
				}
				continue
			}
			return err
		}
		item := read.Interest
		item.Topics = kept
		if done, err := r.writeRemovedRow(ctx, sessionID, item, order, revision, read.layout, sent); err != nil || done {
			return err
		}
	}
	return fmt.Errorf("remove topics from %s's interest record: %w after %d attempts",
		sessionID, ErrInterestTopicsNotRemoved, interestWriteAttempts)
}

// RemoveTopicsOrdered removes topics from sessionID's interest row at interest order order
// (listenerwire.SubscribeRequest.InterestOrder, above 0) and touches no role claim: each
// compare-and-swap is made over a read of the row from the bucket stream's leader, a row that stores
// a higher order refuses it with an *InterestOrderSuperseded and is left as it is, and the removal
// stores the larger of the two orders. A key that holds no row is no error, and a row this build
// cannot decode is left as it is.
func (r *Registry) RemoveTopicsOrdered(ctx context.Context, sessionID string, topics []string, order uint64, sent kvchunk.Sent) error {
	if kvchunk.IsChunkKey(sessionID) {
		return kvchunk.ReservedKey(sessionID)
	}
	err := r.removeInterestTopics(ctx, sessionID, topics, order, sent)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	return err
}

func (r *Registry) supersededAtLeader(ctx context.Context, sessionID string, order uint64) error {
	read, _, err := r.readRow(ctx, sessionID, readLeader)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
		return nil
	case err != nil:
		return err
	}
	return SupersededOrder(sessionID, read.InterestOrder, order)
}

func (r *Registry) raiseStoredOrder(ctx context.Context, sessionID string, order uint64, sent kvchunk.Sent) error {
	for range interestWriteAttempts {
		read, revision, err := r.readRow(ctx, sessionID, readLeader)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
			return nil
		case err != nil:
			return err
		}
		if done, err := r.writeRaisedOrder(ctx, sessionID, read, order, revision, sent); err != nil || done {
			return err
		}
	}
	return fmt.Errorf("store interest order %d in %s's interest record: %w after %d attempts",
		order, sessionID, ErrInterestTopicsNotRemoved, interestWriteAttempts)
}

func (r *Registry) writeRaisedOrder(ctx context.Context, sessionID string, read storedRow, order, revision uint64, sent kvchunk.Sent) (bool, error) {
	if refused := SupersededOrder(sessionID, read.InterestOrder, order); refused != nil {
		return false, refused
	}
	if order <= read.InterestOrder {
		return true, nil
	}
	item := read.Interest
	item.InterestOrder = order
	buf, err := encodeInterest(item)
	if err != nil {
		return false, err
	}
	written, epoch, err := r.putInterestAt(ctx, sessionID, item, buf, revision, read.layout, sent)
	if err != nil || !written.Stored {
		return false, err
	}
	r.recordInterest(storedRow{Interest: item, layout: written.Layout}, written.Revision, epoch, nil)
	return true, nil
}

func (r *Registry) writeRemovedRow(ctx context.Context, sessionID string, item Interest, order, revision uint64, layout kvchunk.Layout, sent kvchunk.Sent) (bool, error) {
	if refused := SupersededOrder(sessionID, item.InterestOrder, order); refused != nil {
		return false, refused
	}
	item.InterestOrder = max(item.InterestOrder, order)
	roles, err := r.controllerLaneRoles(ctx, sessionID, item.Topics)
	if err != nil {
		return false, err
	}
	item.Topics = dropPrivateStreamTopics(sessionID, roles, item.Topics)
	if !item.Stopped {
		item.UpdatedAt = r.now().UnixMilli()
	}
	buf, err := encodeInterest(item)
	if err != nil {
		return false, err
	}
	written, epoch, err := r.putInterestAt(ctx, sessionID, item, buf, revision, layout, sent)
	if err != nil || !written.Stored {
		return false, err
	}
	r.recordInterest(storedRow{Interest: item, layout: written.Layout}, written.Revision, epoch, nil)
	return true, nil
}

func first(value string, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
