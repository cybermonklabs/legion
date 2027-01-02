package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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

func (r *Registry) planInterest(ctx context.Context, sessionID string, requested []string, read interestRead) (InterestPlan, error) {
	cur, revision, err := r.getLatest(ctx, sessionID, read)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
		return InterestPlan{}, err
	}
	roles, err := r.controllerLaneRoles(ctx, sessionID, cur.Topics, requested)
	if err != nil {
		return InterestPlan{}, err
	}
	return InterestPlan{
		Roles:      roles,
		Topics:     MergedTopics(sessionID, roles, cur.Topics, requested),
		Held:       cur.Topics,
		Revision:   revision,
		WasStopped: cur.Stopped,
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
// apart from UpdatedAt, the row is younger than InterestRefreshAge (interestRow), and no write of
// the row sent at its revision went without an answer (RemovalUnanswered), as a role claim's merge
// does (mergeStoredRow). Such a write can still reach the bucket, and it names the revision it
// read, so a write of the unchanged row at that revision settles which of the two stands: either
// the bucket refuses the earlier one, or it refuses this write and the caller plans again. Any
// other unchanged row is rewritten at most once per
// InterestRefreshAge by these writes, and by no heartbeat that takes the listener's unchanged
// path, which writes no row, so while the session changes nothing a live row's UpdatedAt lags its
// last heartbeat until the listener's next full registration of it. Reap counts a row's age from
// the later of its UpdatedAt and the session's last heartbeat, so that lag never shortens a paused
// session's grace where the listener knows the heartbeat, and where it knows none Reap stops a row
// with subscriptions to keep rather than delete it. The session row (session.SessionRegistry.Put)
// is written on every heartbeat: its bucket's MaxAge is the liveness clock, and NATS connect
// notices ($SYS) are not available to replace it.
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
// row (ErrMalformedInterest) are compared at their revisions.
//
// It answers the row the session's record now holds and the revision the bucket holds it at: the
// one the write landed at, or, for a row the heartbeat skip left alone, the one the read found it
// at. sent is the series the caller counts this call's bucket writes on, nil for none: each chunk,
// head and delete of a replaced chunk the write sends, a refused head included, counted as it is
// sent (putInterestAt, kvchunk.Write); a skip sends nothing.
func (r *Registry) UpsertPlanned(ctx context.Context, item Interest, plan InterestPlan, sent kvchunk.Sent) (Interest, uint64, error) {
	read := readBucket
	if plan.read == readLeader {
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
	if unchanged && !r.RemovalUnanswered(item.SessionID, revision) {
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
// (SetRoleWithPrevious), and claiming a role must not clear the row's Cwd. A plan that drops the
// directory (InterestPlan.DropsDir) leaves the row the one that the request names, or none.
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
	}
	item.MachineID = first(requested.MachineID, cur.MachineID)
	item.Dir = requested.Dir
	if !plan.DropsDir {
		item.Dir = first(requested.Dir, cur.Dir)
	}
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
	here := topics
	var held []string
	if guard, _ := r.guards(); guard != nil {
		here = make([][]string, len(topics))
		for i, set := range topics {
			for _, topic := range set {
				role, lane := bus.ControllerNoticeRole(topic)
				switch {
				case !lane || r.Serves(role):
					here[i] = append(here[i], topic)
				case !slices.Contains(held, role) && r.holdsElsewhere(ctx, sessionID, role, i == 0):
					held = append(held, role)
				}
			}
		}
	}
	holders, err := r.ReadLaneHolders(ctx, here...)
	if err != nil {
		return nil, fmt.Errorf("decide whether %s holds a controller notice lane: %w", sessionID, err)
	}
	held = append(held, holders.heldBy(sessionID)...)
	slices.Sort(held)
	return held, nil
}

func (r *Registry) holdsElsewhere(ctx context.Context, sessionID, role string, stored bool) bool {
	_, elsewhere := r.guards()
	if elsewhere == nil {
		return stored
	}
	holds, err := elsewhere(ctx, role, sessionID)
	if err != nil {
		return stored
	}
	return holds
}

// ReadLaneHoldersFor is ReadLaneHolders for the topics of sessionID alone: for a role that another program
// serves it names sessionID where that program does, and nobody else.
func (r *Registry) ReadLaneHoldersFor(ctx context.Context, sessionID string, topics []string) (LaneHolders, error) {
	guard, holdsElsewhere := r.guards()
	if guard == nil || holdsElsewhere == nil {
		return r.ReadLaneHolders(ctx, topics)
	}
	var here []string
	elsewhere := LaneHolders{}
	for _, topic := range topics {
		role, lane := bus.ControllerNoticeRole(topic)
		if _, weighed := elsewhere[role]; !lane || weighed {
			continue
		}
		if r.Serves(role) {
			here = append(here, topic)
			continue
		}
		holds, err := holdsElsewhere(ctx, role, sessionID)
		if err != nil {
			return nil, err
		}
		elsewhere[role] = ""
		if holds {
			elsewhere[role] = sessionID
		}
	}
	holders, err := r.ReadLaneHolders(ctx, here)
	if err != nil {
		return nil, err
	}
	maps.Copy(elsewhere, holders)
	return elsewhere, nil
}

// FollowRole adds the topic of role to the interest row of sessionID, for a claim of the role that
// another program took, and takes it out of the row of replaced, whom the claim took the role from.
func (r *Registry) FollowRole(ctx context.Context, sessionID, machineID, role, replaced string, sent kvchunk.Sent) (Interest, error) {
	item, err := r.mergeStoredRow(ctx, Interest{SessionID: sessionID, MachineID: machineID}, []string{contracts.RoleTopicPrefix + role}, sent)
	r.unfollowReplaced(ctx, role, replaced, sessionID, sent)
	return item, err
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
				return nil, &laneHolderError{role: role, cause: err}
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
	if kvchunk.IsChunkKey(sessionID) {
		return InterestRemoval{}, kvchunk.ReservedKey(sessionID)
	}
	if len(topics) == 0 {
		record, _, err := r.getWithRevision(ctx, sessionID, readBucket)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
			return InterestRemoval{}, err
		}
		weighed, superseded, err := r.releaseAllRoleClaims(ctx, sessionID, record.Topics, release)
		if err != nil {
			return InterestRemoval{}, err
		}
		took, err := r.deregisterInterests(ctx, sessionID, record.Topics, weighed, superseded, sent)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return InterestRemoval{}, err
		}
		return InterestRemoval{Superseded: superseded, TookTopic: took}, nil
	}
	release.handsBack = release.ClientInstanceID == "" && !release.Force
	kept, superseded, err := r.releaseRoleClaims(ctx, sessionID, topics, release)
	if err != nil {
		return InterestRemoval{}, err
	}
	topics = topicsExcept(topics, kept)
	if len(topics) == 0 {
		return InterestRemoval{Removed: topics, Superseded: superseded}, nil
	}
	others := r.otherFormsHeld(ctx, sessionID, topics)
	took, err := r.removeInterestTopics(ctx, sessionID, topics, sent)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return InterestRemoval{Superseded: superseded}, nil
	}
	if err != nil {
		return InterestRemoval{}, releasedInPart(slices.ContainsFunc(topics, TopicOfRole), release.FailedAtRow(topics, err))
	}
	return InterestRemoval{Removed: slices.Concat(topics, others), Superseded: superseded, TookTopic: took}, nil
}

// TopicRemoval is the topics that RemoveTopics took out of a session's interest row, which its caller
// can store again until End.
type TopicRemoval struct {
	Taken     []string
	sessionID string
	registry  *Registry
	since     []func(topic string) bool
}

type openRemovals struct {
	mu   sync.Mutex
	open map[string][]*TopicRemoval
}

func (o *openRemovals) begin(removal *TopicRemoval) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.open == nil {
		o.open = map[string][]*TopicRemoval{}
	}
	o.open[removal.sessionID] = append(o.open[removal.sessionID], removal)
}

func (o *openRemovals) end(removal *TopicRemoval) {
	o.mu.Lock()
	defer o.mu.Unlock()
	left := slices.DeleteFunc(o.open[removal.sessionID], func(other *TopicRemoval) bool { return other == removal })
	if len(left) == 0 {
		delete(o.open, removal.sessionID)
		return
	}
	o.open[removal.sessionID] = left
}

// note is called after a removal has read the row and before it writes it, so a row that Restore reads
// holds no write of a removal that it does not know. RemoveTopics does not call it: of two such
// removals of one topic only the first takes it out of the row, and it alone can store it again.
func (o *openRemovals) note(sessionID string, removes func(topic string) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, removal := range o.open[sessionID] {
		removal.since = append(removal.since, removes)
	}
}

func (o *openRemovals) still(removal *TopicRemoval, topics []string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
		return slices.ContainsFunc(removal.since, func(removes func(topic string) bool) bool { return removes(topic) })
	})
}

// RemoveTopics takes topics, in every form, out of sessionID's interest row and answers those it took,
// the ones that the row its write replaced held. The caller ends the removal it answers. It weighs no
// role claim, where Remove marks a claim that it may not free as handed back: it is for a caller that
// decides about the session's claims by itself.
func (r *Registry) RemoveTopics(ctx context.Context, sessionID string, topics []string, sent kvchunk.Sent) (*TopicRemoval, error) {
	removal := &TopicRemoval{sessionID: sessionID, registry: r}
	if len(topics) == 0 {
		return removal, nil
	}
	r.removals.begin(removal)
	taken, err := r.takeInterestTopics(ctx, sessionID, topics, true, sent)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		removal.End()
		return nil, err
	}
	removal.Taken = taken.topics
	return removal, nil
}

// End ends the time in which the topics can be stored again.
func (t *TopicRemoval) End() { t.registry.removals.end(t) }

// Restore stores topics on the session's interest row again and answers those the row then holds. A
// topic that an unsubscribe through this registry has named since stays out: the row does not show
// that, because it does not hold the topic. An unsubscribe through another process is not seen, and
// the topic is stored again. A topic that another RemoveTopics has named since is stored too, so what
// was stored has to be judged once more, by the caller or by a later pass. A session whose row is gone
// gets none. A write that failed can have landed with its answer lost, so beside its error the topics
// are answered too. Where other writers change the row under every attempt, it stores nothing and logs
// that at WARN: a topic then stays out until a registration or a subscribe names it.
func (t *TopicRemoval) Restore(ctx context.Context, topics []string, sent kvchunk.Sent) ([]string, error) {
	r := t.registry
	for range restoreAttempts {
		row, revision, err := r.readRow(ctx, t.sessionID, readLeader)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		topics = r.removals.still(t, topics)
		item := row.Interest
		if item.Topics = Merge(Interest{Topics: slices.Clone(row.Topics)}, topics).Topics; len(item.Topics) == len(row.Topics) {
			return topics, nil
		}
		slices.Sort(item.Topics)
		written, _, err := r.writeChangedRow(ctx, t.sessionID, item, len(row.Topics), revision, row.layout, sent)
		if err != nil {
			return topics, err
		}
		if written {
			return topics, nil
		}
	}
	r.logger().Warn("registry could not store topics again on an interest record that other writers kept changing; each stays out until a registration or a subscribe names it",
		slog.String("session_id", t.sessionID), slog.Any("topics", topics))
	return nil, nil
}

// HeldLanes answers those of topics that are the lane of a role sessionID holds, by the claims that
// the bucket's stream leader holds. It answers those it read beside an error, and passes over the lane of a
// role that the guard refuses.
func (r *Registry) HeldLanes(ctx context.Context, sessionID string, topics []string) ([]string, error) {
	var held []string
	var failures []error
	for _, topic := range topics {
		role, lane := roleOfTopic(topic)
		if !lane || !r.Serves(role) {
			continue
		}
		claim, err := r.RoleClaimFromLeader(ctx, role)
		if err != nil {
			failures = append(failures, err)
		} else if claim.HolderSessionID == sessionID {
			held = append(held, topic)
		}
	}
	return held, errors.Join(failures...)
}

type InterestRemoval struct {
	Removed    []string
	Superseded []string
	// TookTopic says the write that landed took a topic off the stored row; Removed also names
	// topics the row never held.
	TookTopic bool
}

func (r *Registry) deregisterInterests(ctx context.Context, sessionID string, topics, weighed, superseded []string, sent kvchunk.Sent) (bool, error) {
	keep := func(topic string) bool {
		role, ok := roleOfTopic(topic)
		return ok && (slices.Contains(superseded, role) || !slices.Contains(weighed, role))
	}
	if !slices.ContainsFunc(topics, keep) {
		return r.removeInterestTopics(ctx, sessionID, nil, sent)
	}
	return r.removeInterestTopicsExcept(ctx, sessionID, keep, sent)
}

func (r *Registry) otherFormsHeld(ctx context.Context, sessionID string, topics []string) []string {
	record, _, err := r.getWithRevision(ctx, sessionID, readCache)
	if err != nil {
		return nil
	}
	interests := make(map[string]bool, len(topics))
	for _, topic := range topics {
		interests[oneInterest(topic)] = true
	}
	var others []string
	for _, topic := range record.Topics {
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

const restoreAttempts = 32

var ErrInterestTopicsNotRemoved = errors.New("the interest record changed under every attempt to remove topics from it")

var ErrInterestTopicsNotMerged = errors.New("the interest record changed under every attempt to merge topics into it")

func (r *Registry) removeInterestTopics(ctx context.Context, sessionID string, topics []string, sent kvchunk.Sent) (bool, error) {
	taken, err := r.takeInterestTopics(ctx, sessionID, topics, false, sent)
	return taken.shrankRow, err
}

type takenTopics struct {
	topics    []string
	shrankRow bool
}

func (r *Registry) takeInterestTopics(ctx context.Context, sessionID string, topics []string, restorable bool, sent kvchunk.Sent) (takenTopics, error) {
	removes := func(topic string) bool { return len(Remove(Interest{Topics: []string{topic}}, topics).Topics) == 0 }
	for attempt := range interestWriteAttempts {
		from := readCache
		if attempt > 0 {
			from = readLeader
		}
		read, stands, err := r.readRow(ctx, sessionID, from)
		if !restorable {
			r.removals.note(sessionID, removes)
		}
		switch {
		case errors.Is(err, nats.ErrKeyNotFound) && from != readLeader:
			continue
		case err == nil && from == readCache && stands == 0:
			continue
		case errors.Is(err, ErrMalformedInterest) && len(topics) == 0:
			deleted, err := r.deleteInterestAt(ctx, sessionID, stands, read.layout, sent)
			if err != nil || deleted {
				return takenTopics{shrankRow: deleted}, err
			}
			continue
		case errors.Is(err, ErrMalformedInterest):
			r.logger().Warn("registry left an interest record it cannot decode unchanged",
				slog.String("session_id", sessionID),
				slog.Any("topics", topics),
			)
			return takenTopics{}, nil
		case err != nil:
			return takenTopics{}, err
		}
		left := Remove(read.Interest, topics)
		written, shrank, err := r.writeChangedRow(ctx, sessionID, left, len(read.Topics), stands, read.layout, sent)
		if err != nil {
			return takenTopics{}, err
		}
		if written {
			return takenTopics{topics: topicsExcept(read.Topics, left.Topics), shrankRow: shrank}, nil
		}
	}
	return takenTopics{}, fmt.Errorf("remove topics from %s's interest record: %w after %d attempts",
		sessionID, ErrInterestTopicsNotRemoved, interestWriteAttempts)
}

func (r *Registry) removeInterestTopicsExcept(ctx context.Context, sessionID string, keep func(topic string) bool, sent kvchunk.Sent) (bool, error) {
	removes := func(topic string) bool { return !keep(topic) }
	for attempt := range interestWriteAttempts {
		from := readCache
		if attempt > 0 {
			from = readLeader
		}
		read, revision, err := r.readRow(ctx, sessionID, from)
		r.removals.note(sessionID, removes)
		ends := errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest)
		kept := []string{}
		switch {
		case ends:
		case err != nil:
			return false, err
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
				return false, nil
			}
			return false, err
		}
		item := read.Interest
		item.Topics = kept
		if written, shrank, err := r.writeChangedRow(ctx, sessionID, item, len(read.Topics), revision, read.layout, sent); err != nil || written {
			return shrank, err
		}
	}
	return false, fmt.Errorf("remove topics from %s's interest record: %w after %d attempts",
		sessionID, ErrInterestTopicsNotRemoved, interestWriteAttempts)
}

func (r *Registry) writeChangedRow(ctx context.Context, sessionID string, item Interest, previousTopics int, revision uint64, layout kvchunk.Layout, sent kvchunk.Sent) (written, shrank bool, err error) {
	roles, err := r.controllerLaneRoles(ctx, sessionID, item.Topics)
	if err != nil {
		return false, false, err
	}
	item.Topics = dropPrivateStreamTopics(sessionID, roles, item.Topics)
	if !item.Stopped {
		item.UpdatedAt = r.now().UnixMilli()
	}
	buf, err := encodeInterest(item)
	if err != nil {
		return false, false, err
	}
	stored, epoch, err := r.putInterestAt(ctx, sessionID, item, buf, revision, layout, sent)
	if err != nil || !stored.Stored {
		return false, false, err
	}
	r.recordInterest(storedRow{Interest: item, layout: stored.Layout}, stored.Revision, epoch, nil)
	return true, len(item.Topics) < previousTopics, nil
}

type unansweredWrite struct {
	epoch    uint64
	revision uint64
	at       time.Time
}

func (r *Registry) noteUnansweredWrite(sessionID string, epoch, revision uint64) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.unanswered, func(_ string, noted unansweredWrite) bool {
		return now.Sub(noted.at) > InterestRefreshAge
	})
	if noted := r.unanswered[sessionID]; epoch < noted.epoch || epoch == noted.epoch && revision < noted.revision {
		return
	}
	if r.unanswered == nil {
		r.unanswered = make(map[string]unansweredWrite)
	}
	r.unanswered[sessionID] = unansweredWrite{epoch: epoch, revision: revision, at: now}
}

// RemovalUnanswered says whether this registry sent a write of the session's interest row at
// revision and got no answer, so that the bucket can still take it over the row as it stands there.
// Every such write counts as a removal of topics, since a registration takes off the topics that its
// plan withholds. A registration or a role claim that finds nothing to change then writes the row
// all the same (UpsertPlanned). Every stored write of the row moves its revision, and so ends this.
//
// The registry forgets such a write once it is more than InterestRefreshAge old and another one
// goes without an answer. By then the row at that revision is as old, so a registration on the
// listener's full path rewrites it for its age. A session that sent no registration since takes that
// path too, unless the operator holds sessions live for longer than InterestRefreshAge
// (session.LiveWindow): a write that lands so late can then still take its topics off.
func (r *Registry) RemovalUnanswered(sessionID string, revision uint64) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	noted, ok := r.unanswered[sessionID]
	return ok && noted.revision == revision
}

func first(value string, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
