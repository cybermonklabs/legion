package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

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
		if revision == 0 {
			return r.createInterestHead(ctx, kv, sessionID, head)
		}
		return kv.UpdateWithin(ctx, sessionID, head, revision)
	}, r.now, r.logger(), interestRecord, sent)
	if err != nil && !kvchunk.Refused(err) {
		r.noteUnansweredWrite(sessionID, epoch, revision)
	}
	return written, epoch, err
}

const interestRecordWriter = "interest_record"

func (r *Registry) createInterestHead(ctx context.Context, kv bus.KeyValue, sessionID string, head []byte) (uint64, error) {
	api := bus.JetStreamAPI{Requests: cmp.Or[bus.Requester](r.interestRequests, bus.ConnRequester{Conn: kv.Conn()}), Unreadable: r.subjectGuard.Unreadable}
	revision, err := bus.CreateIfAbsentKeepingRead(ctx, api, "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+sessionID, interestRecordWriter, func(ctx context.Context) (uint64, error) {
		return kv.UpdateWithin(ctx, sessionID, head, 0)
	})
	if errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrChangedSinceRead) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return revision, err
}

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

func CoveringTopics(topics []string) []string {
	unique := slices.Compact(slices.Sorted(slices.Values(topics)))
	forms := make([][]string, len(unique))
	carries := make([]bool, len(unique))
	byHead := map[string][]int{}
	longest := 0
	for i, topic := range unique {
		forms[i] = contracts.TopicForms(topic)
		carries[i] = !slices.ContainsFunc(forms[i], func(form string) bool { return !consumerCarries(form) })
		if carries[i] {
			for _, form := range forms[i] {
				head := literalHead(form)
				byHead[head] = append(byHead[head], i)
				longest = max(longest, len(head))
			}
		}
	}
	tokens := make([][][]string, len(unique))
	tokensOf := func(i int) [][]string {
		if tokens[i] == nil {
			tokens[i] = make([][]string, len(forms[i]))
			for k, form := range forms[i] {
				tokens[i][k] = strings.Split(form, ".")
			}
		}
		return tokens[i]
	}
	covers := func(pattern, subject int) bool {
		if !carries[pattern] {
			return false
		}
		patterns := tokensOf(pattern)
		for _, form := range tokensOf(subject) {
			if !slices.ContainsFunc(patterns, func(p []string) bool { return bus.TokensContain(p, form) }) {
				return false
			}
		}
		return true
	}
	kept := make([]string, 0, len(unique))
	for i, topic := range unique {
		coveredBy := func(j int) bool { return j != i && covers(j, i) && (j < i || !covers(i, j)) }
		covered := slices.ContainsFunc(byHead[topic], coveredBy)
		for at := 0; at < len(topic) && at <= longest && !covered; at++ {
			if at == 0 || topic[at-1] == '.' {
				covered = slices.ContainsFunc(byHead[topic[:at]], coveredBy)
			}
		}
		if !covered {
			kept = append(kept, topic)
		}
	}
	return kept
}

func literalHead(form string) string {
	at := 0
	for token := range strings.SplitSeq(form, ".") {
		if token == "*" || token == ">" {
			return form[:at]
		}
		at += len(token) + 1
	}
	return form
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
