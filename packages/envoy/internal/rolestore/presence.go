package rolestore

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

type presences struct {
	bucket *Bucket
	js     jetstream.JetStream
	logger *slog.Logger
}

// Read asks first whether the listeners and the read service write the presences, so an old record is never judged
// by a writer that came back after it was read. It asks for the age of the store last. If the store was lost
// before the record was looked for, the answer has the age of the new one, and a missing record does not
// count as gone.
func (p presences) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	var writers [2]presence.ServiceRecord
	var reads sync.WaitGroup
	for i, key := range [...]string{native.ListenersKey, native.ReadServiceKey} {
		reads.Go(func() {
			var err error
			if writers[i], err = atLeader(ctx, func(ctx context.Context) (presence.ServiceRecord, error) {
				return presence.ReadServiceRecord(ctx, p.js, key)
			}); err != nil {
				p.logger.WarnContext(ctx, "nobody knows whether a writer of the presences runs, so none of its sessions counts as away", "writer", key, "error", err)
			}
		})
	}
	reads.Wait()
	seen, err := atLeader(ctx, func(ctx context.Context) (presence.SessionPresence, error) {
		return presence.ReadSession(ctx, p.js, session)
	})
	if err != nil {
		return rolelease.Presence{}, err
	}
	now := time.Now()
	answer := rolelease.Presence{Read: true, WriterAway: !writers[0].AbsenceKnown(now), ReadServiceAway: !writers[1].AbsenceKnown(now)}
	if i := slices.IndexFunc(seen.Entries, func(entry presence.PresenceEntry) bool { return entry.ClientInstanceID == process }); i >= 0 {
		answer.Seen = seen.Entries[i].StoredAt
	} else if err := p.absent(ctx, session, process); err != nil {
		return rolelease.Presence{}, err
	}
	store, err := p.bucket.info(ctx)
	if err != nil {
		return rolelease.Presence{}, err
	}
	answer.Since = store.Created
	return answer, nil
}

func (p presences) absent(ctx context.Context, session, process string) error {
	key, err := native.PresenceKey(session, process)
	if err != nil {
		return err
	}
	read, err := atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.bucket.listed(ctx, key) })
	if err == nil && !read.Absent() {
		err = fmt.Errorf("the presence %s was written while it was read", key)
	}
	return err
}

func (p presences) Known(ctx context.Context) (map[roleservice.Process]bool, error) {
	keys, err := p.bucket.Keys(ctx, ">")
	if err != nil {
		return nil, err
	}
	known := make(map[roleservice.Process]bool, len(keys))
	for _, key := range keys {
		if process, ok := processOf(key); ok {
			known[process] = true
		}
	}
	return known, nil
}

func processOf(key string) (roleservice.Process, bool) {
	session, token, _ := strings.Cut(key, ".")
	id, _ := base64.RawURLEncoding.DecodeString(token)
	process := roleservice.Process{Session: session, ID: string(id)}
	written, err := native.PresenceKey(process.Session, process.ID)
	return process, err == nil && written == key
}
