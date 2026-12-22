//go:build natslive

package presence_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// recordOf is p as a vector's record holds it: plain JSON values under the record's names.
func recordOf(p native.Presence) map[string]any {
	capabilities := make([]any, len(p.Capabilities))
	for i, capability := range p.Capabilities {
		capabilities[i] = capability
	}
	record := map[string]any{
		"protocol":           float64(native.PresenceProtocol),
		"session_id":         p.SessionID,
		"client_instance_id": p.ClientInstanceID,
		"instance_missing":   p.InstanceMissing(),
		"plugin":             p.Plugin,
		"plugin_version":     p.PluginVersion,
		"machine_id":         p.MachineID,
		"host":               p.Host,
		"dir":                p.Dir,
		"title":              p.Title,
		"capabilities":       capabilities,
	}
	if place := p.TmuxPlace; place != nil {
		tmux := map[string]any{
			"socket":       place.Socket,
			"server_pid":   place.ServerPID,
			"session_name": place.SessionName,
			"window_id":    place.WindowID,
			"window_index": float64(place.WindowIndex),
			"window_name":  place.WindowName,
			"pane_id":      place.PaneID,
			"pane_index":   float64(place.PaneIndex),
			"zoomed":       place.Zoomed,
		}
		if place.Layout != "" {
			tmux["layout"] = place.Layout
		}
		record["tmux_place"] = tmux
	}
	return record
}

// Write stores each shared presence vector's record under the vector's key as the vector's exact
// bytes, which native's codec decodes back to the vector's record, on a three-server cluster. The
// two instances of ses_a are two keys, and its client with no instance id keeps the key ses_a._,
// whose value names no instance and says it is missing: no id is made up for it. ReadSession then
// reads ses_a's three entries, each the instance its key names at the revision its write answered.
// A record of another session than the one the write names is refused before anything is sent.
func TestPresenceWritesMatchTheSharedVectors(t *testing.T) {
	r := startRig(t)
	ctx := testnats.Context(t)
	vectors := presenceVectors(t)
	written := map[string]presence.PresenceEntry{}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			record := v.record(t)
			revision, err := presence.Write(ctx, r.conn, record.SessionID, record)
			require.NoError(t, err)
			r.settle(t)
			entry, err := r.kv.Get(ctx, v.Key)
			require.NoError(t, err, "the bucket holds no entry under the vector's key %s", v.Key)
			require.Equal(t, revision, entry.Revision())
			require.Equal(t, v.Value, string(entry.Value()), "the bytes stored under %s", v.Key)
			stored, err := native.DecodePresence(entry.Value())
			require.NoError(t, err)
			var want map[string]any
			require.NoError(t, json.Unmarshal(v.Record, &want))
			require.Equal(t, want, recordOf(stored))
			if record.SessionID == "ses_a" {
				written[v.Key] = presence.PresenceEntry{ClientInstanceID: record.ClientInstanceID, InstanceMissing: record.InstanceMissing(), Revision: revision}
			}
		})
	}
	first, second, missing := instanceVectors(t)
	require.Len(t, written, 3, "ses_a's two instances and its client with no instance id were written under three keys")
	require.NotEqual(t, first.Key, second.Key)
	require.Equal(t, "ses_a."+native.PresenceMissingInstance, missing.Key)
	session, err := presence.ReadSession(ctx, r.js, "ses_a")
	require.NoError(t, err)
	require.True(t, session.Present)
	var read []presence.PresenceEntry
	for _, entry := range session.Entries {
		require.False(t, entry.StoredAt.IsZero(), "an entry with no stored time")
		entry.StoredAt = time.Time{}
		read = append(read, entry)
	}
	require.ElementsMatch(t, []presence.PresenceEntry{written[first.Key], written[second.Key], written[missing.Key]}, read)
	require.Equal(t, presence.PresenceEntry{InstanceMissing: true, Revision: written[missing.Key].Revision}, written[missing.Key])

	t.Run("a record of another session is refused", func(t *testing.T) {
		_, err := presence.Write(ctx, r.conn, "ses_other", first.record(t))
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		other, err := presence.ReadSession(ctx, r.js, "ses_other")
		require.NoError(t, err)
		require.False(t, other.Present, "the refused write stored %+v", other.Entries)
	})
}

// clientTimes is value, a presence value, with two time fields of a client whose clock reads
// claimed: an RFC 3339 stored_at and a unix updated_at. native's codec refuses either, so no write
// through Write stores one; a client that puts its own bytes can.
func clientTimes(value string, claimed time.Time) []byte {
	return fmt.Appendf(nil, `%s,"stored_at":%q,"updated_at":%d}`, strings.TrimSuffix(value, "}"), claimed.UTC().Format(time.RFC3339Nano), claimed.Unix())
}

// A presence's age is its entry's server-stored time. On a three-server cluster in this process,
// whose servers read the test's own clock, one instance of ses_a is written through Write and
// another put by a client whose clock runs an hour behind, its value claiming in two time fields a
// moment an hour before the server stores it. ReadSession answers each entry at its write's
// revision, stored between the moments just before and just after its write, never at the moment
// the value claims. Under a reader's clock 299, 300 and 301 seconds past an entry's stored time
// its age is exactly that, and under a clock 300 seconds past the write it is 300 seconds and at
// most the write's own span more, for the entry whose value claims an hour less too.
func TestPresenceAgeIsTheEntryStoredTime(t *testing.T) {
	r := startRig(t)
	ctx := testnats.Context(t)
	first, second, _ := instanceVectors(t)
	type write struct {
		before, after time.Time
		revision      uint64
	}
	writes := map[string]write{}

	before := time.Now()
	revision, err := presence.Write(ctx, r.conn, "ses_a", first.record(t))
	require.NoError(t, err)
	writes[first.record(t).ClientInstanceID] = write{before: before, after: time.Now(), revision: revision}

	claimed := time.Now().Add(-time.Hour)
	behind := clientTimes(second.Value, claimed)
	_, err = native.DecodePresence(behind)
	require.Error(t, err, "native's codec reads a presence that holds a client's time")
	before = time.Now()
	revision, err = r.kv.Put(ctx, second.Key, behind)
	require.NoError(t, err)
	writes[second.record(t).ClientInstanceID] = write{before: before, after: time.Now(), revision: revision}
	r.settle(t)

	session, err := presence.ReadSession(ctx, r.js, "ses_a")
	require.NoError(t, err)
	require.Len(t, session.Entries, 2)
	for _, entry := range session.Entries {
		w, found := writes[entry.ClientInstanceID]
		require.True(t, found, "an entry of an instance nothing wrote: %+v", entry)
		require.Equal(t, w.revision, entry.Revision)
		require.False(t, entry.StoredAt.Before(w.before) || entry.StoredAt.After(w.after),
			"instance %s: stored at %s, not between %s and %s, the moments around its write (its value claims %s)",
			entry.ClientInstanceID, entry.StoredAt, w.before, w.after, claimed)
		for _, offset := range []time.Duration{299 * time.Second, 300 * time.Second, 301 * time.Second} {
			require.Equal(t, offset, entry.Age(entry.StoredAt.Add(offset)), "instance %s", entry.ClientInstanceID)
		}
		age := entry.Age(w.after.Add(300 * time.Second))
		require.GreaterOrEqual(t, age, 300*time.Second, "instance %s", entry.ClientInstanceID)
		require.LessOrEqual(t, age, 300*time.Second+w.after.Sub(w.before), "instance %s", entry.ClientInstanceID)
	}
}
