package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const interestRecord = "interest record"

type storedRow struct {
	Interest
	layout kvchunk.Layout
}

func (r *Registry) decodeStoredLocked(entry kvwatch.Entry) (storedRow, bool, error) {
	record, layout, err := r.chunks.Join(entry.Value)
	if err != nil {
		return storedRow{}, false, err
	}
	stored, err := decodeRecord(entry.Key, record, layout)
	return stored, err == nil, err
}

func decodeRecord(key string, record []byte, layout kvchunk.Layout) (storedRow, error) {
	item, err := boundInterest(key, record)
	if err != nil {
		return storedRow{}, err
	}
	return storedRow{Interest: item, layout: layout}, nil
}

func (r *Registry) decodeEntry(ctx context.Context, kv bus.KeyValue, sessionID string, value []byte, revision uint64) (storedRow, uint64, error) {
	record, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, value, revision)
	if errors.Is(err, kvchunk.ErrDamaged) {
		return storedRow{}, revision, r.malformedRecord(sessionID, revision, err)
	}
	if err != nil {
		return storedRow{}, 0, err
	}
	stored, err := decodeRecord(sessionID, record, layout)
	if err != nil {
		return storedRow{}, revision, r.malformedRecord(sessionID, revision, err)
	}
	return stored, revision, nil
}

func (r *Registry) malformedRecord(sessionID string, revision uint64, err error) error {
	msg := "registry read an interest record it cannot decode"
	if errors.Is(err, ErrInterestUnbound) {
		msg = "registry read an interest record that is no row of its key"
	}
	return r.malformedRecordAs(msg, sessionID, revision, err)
}

func (r *Registry) malformedRecordAs(msg, sessionID string, revision uint64, err error) error {
	r.logger().Warn(msg,
		slog.String("session_id", sessionID),
		slog.Uint64("revision", revision),
		slog.String("error", err.Error()),
	)
	return fmt.Errorf("%w: %w", ErrMalformedInterest, err)
}

func (r *Registry) putInterestAt(ctx context.Context, sessionID string, row Interest, record []byte, revision uint64, replaced kvchunk.Layout, sent kvchunk.Sent) (kvchunk.Written, uint64, error) {
	kv, epoch := r.watcher.Handle()
	view := func(room int) ([]byte, error) {
		return ChunkedRecordView(room, row.Topics, func(topics []string) ([]byte, error) {
			seen := row
			seen.Topics = topics
			return json.Marshal(seen)
		})
	}
	written, err := kvchunk.Write(ctx, kv, sessionID, record, view, replaced, func(ctx context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
		return kv.UpdateWithin(ctx, sessionID, head, revision)
	}, r.now, r.logger(), interestRecord, sent)
	return written, epoch, err
}

// ChunkedRecordView is the view of a record of topics that a manifest carries for a listener of an
// earlier build (kvchunk.Write), encoded by encode with the topics it keeps, in at most room bytes.
// Such a listener reads a manifest as a record of its own type and does not join its chunks, so
// the view is the record with a topic list that matches every subject topics match and fits: the
// covering topics first (CoveringTopics), the same subjects in fewer topics. When those do not
// fit, the topics a session consumer's filter carries (consumerCarries) are reduced as that filter
// is (bus.ReduceFilterSubjects), inside the literal families they name, which may match more of
// those families' subjects; the role lanes and every topic the filter does not carry stay as they
// are, so no reduction widens to a wildcard over every subject. A record whose topics fit neither
// is bus.ErrTooLarge.
func ChunkedRecordView(room int, topics []string, encode func(topics []string) ([]byte, error)) ([]byte, error) {
	covering := CoveringTopics(topics)
	view, err := encode(covering)
	if err != nil {
		return nil, err
	}
	if len(view) <= room {
		return view, nil
	}
	var kept, carried []string
	for _, topic := range covering {
		if !strings.HasPrefix(topic, contracts.RoleTopicPrefix) && consumerCarries(topic) {
			carried = append(carried, topic)
		} else {
			kept = append(kept, topic)
		}
	}
	coveringBytes := len(view)
	view, err = encode(slices.Sorted(slices.Values(append(kept, bus.ReduceFilterSubjects(carried)...))))
	if err != nil {
		return nil, err
	}
	if len(view) <= room {
		return view, nil
	}
	return nil, fmt.Errorf("%w: the view of a record of %d topics an earlier build reads takes %d bytes, or %d reduced, past the %d a manifest leaves it",
		bus.ErrTooLarge, len(topics), coveringBytes, len(view), room)
}

func consumerCarries(topic string) bool {
	return bus.StreamCaptures(topic) && bus.CheckFilterSubject(topic) == nil
}

// CoveringTopics is topics without each topic another of them covers, sorted and each once: a list
// that matches every subject topics match, and no other, in fewer topics. A topic is covered when
// every name form of it (contracts.TopicForms, which the subject index matches) is contained by a
// form of the other (bus.SubjectContains); of two that cover each other the first in order stays.
// Only a topic every form of which a session consumer's filter carries (consumerCarries) covers
// another: an earlier build filters a session's consumer on the carried topics of its row alone, so
// a wildcard that filter leaves out - one the stream does not store, or one with a `>` before its
// last token - covering the topics under it would leave the consumer filtering on none of them.
// That rule also keeps every role lane (contracts.RoleTopicPrefix), which a reader of the row
// weighs by its name as well as by what it matches: no subject the stream stores contains a role
// lane, so no carried topic covers one (TestNoStreamSubjectContainsARoleLane).
func CoveringTopics(topics []string) []string {
	unique := slices.Compact(slices.Sorted(slices.Values(topics)))
	forms := make([][]string, len(unique))
	carries := make([]bool, len(unique))
	for i, topic := range unique {
		forms[i] = contracts.TopicForms(topic)
		carries[i] = !slices.ContainsFunc(forms[i], func(form string) bool { return !consumerCarries(form) })
	}
	covers := func(pattern, subject int) bool {
		if !carries[pattern] {
			return false
		}
		for _, form := range forms[subject] {
			if !slices.ContainsFunc(forms[pattern], func(p string) bool { return bus.SubjectContains(p, form) }) {
				return false
			}
		}
		return true
	}
	kept := make([]string, 0, len(unique))
	for i, topic := range unique {
		covered := false
		for j := range unique {
			if j != i && covers(j, i) && (j < i || !covers(i, j)) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, topic)
		}
	}
	return kept
}

func (r *Registry) deleteChunks(ctx context.Context, kv bus.KeyValue, sessionID string, layout kvchunk.Layout, sent kvchunk.Sent) {
	kvchunk.Delete(ctx, kv, layout.Keys(), r.logger(), interestRecord, sessionID, sent)
}

func (r *Registry) collectInterestChunks(ctx context.Context) (int, error) {
	if ready, err := kvchunk.CollectionReady(ctx, r.watcher, kvchunk.WriteBound, r.logger()); !ready {
		return 0, err
	}
	cutoff := r.now().Add(-kvchunk.Grace)
	r.mu.RLock()
	named := map[string]bool{}
	for _, row := range r.cache.All() {
		if row.layout.Chunked() {
			named[row.layout.Generation] = true
		}
	}
	unnamed := r.chunks.Unnamed(func(generation string) bool { return named[generation] }, cutoff)
	kv, _ := r.watcher.Handle()
	r.mu.RUnlock()
	return kvchunk.Collect(ctx, kv, unnamed, r.reaperCounters.ChunksCollected)
}
