package rolestore

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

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
}

// Read asks for the age of the store last. If the store was lost before the record was looked for, the
// answer has the age of the new one, and a missing record does not count as gone.
func (p presences) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	seen, err := atLeader(ctx, func(ctx context.Context) (presence.SessionPresence, error) {
		return presence.ReadSession(ctx, p.js, session)
	})
	if err != nil {
		return rolelease.Presence{}, err
	}
	answer := rolelease.Presence{Read: true}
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

// absent is an error if the process has a record after all. presence.ReadSession passes over one that the
// leader lists and cannot read.
func (p presences) absent(ctx context.Context, session, process string) error {
	key, err := native.PresenceKey(session, process)
	if err != nil {
		return err
	}
	read, err := atLeader(ctx, func(ctx context.Context) (bus.SubjectRead, error) { return p.bucket.listed(ctx, key) })
	if err == nil && read.Listed && !read.Marker {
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

// processOf reads a key back. A key counts only if native.PresenceKey gives it for what was read, so the
// token of a process without an id needs no case of its own: it is no base64.
func processOf(key string) (roleservice.Process, bool) {
	session, token, _ := strings.Cut(key, ".")
	id, _ := base64.RawURLEncoding.DecodeString(token)
	process := roleservice.Process{Session: session, ID: string(id)}
	written, err := native.PresenceKey(process.Session, process.ID)
	return process, err == nil && written == key
}
