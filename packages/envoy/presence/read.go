package presence

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// presenceStream is the stream behind the presence bucket, and keyPrefix the subject prefix of its
// keys.
const (
	presenceStream = "KV_" + native.PresenceBucket
	keyPrefix      = "$KV." + native.PresenceBucket + "."
)

// kvOperationHeader is the header nats.go marks a KV delete or purge marker with, and
// kvDeleteMarker the value of a delete (nats.go v1.55.0 jetstream/kv.go:497-499). A message whose
// header names any operation is a marker, never an entry.
const (
	kvOperationHeader = "KV-Operation"
	kvDeleteMarker    = "DEL"
)

// readSession is the read of session sid's presence that ReadSession answers and StopIf decides
// from, made for op, and answered by the presence bucket's stream leader alone, which holds every
// write the bucket took. A copy of the stream behind the leader would answer a write made a moment
// ago as absent, so the read uses no consumer, which any copy may serve, no direct get, which a copy
// 90% caught up answers (nats-server v2.15.1 server/jetstream_cluster.go:4800-4812), and nothing
// cached:
//   - one stream info of the bucket's stream, $JS.API.STREAM.INFO.KV_envoy_presence, with
//     subjects_filter $KV.envoy_presence.<sid>.*, page after page until every key it counts is
//     read. The stream's leader answers it, and a page that names no leader came from a member
//     answering while the stream has none (server/jetstream_api.go:2100-2133), so it is a failed
//     read, an *Outage, never a session with no keys;
//   - one stream message get of each key's last message, $JS.API.STREAM.MSG.GET.KV_envoy_presence
//     with last_by_subj, which only the stream's leader answers (server/jetstream_api.go:3956-3959).
//     A key whose last message is a delete or purge marker, or which holds none any more, holds no
//     entry.
//
// The stream info is a request of this package's own, since nats.go's stream info gathers every
// page and keeps only the last page's cluster; the message get is nats.go's legacy GetLastMsg,
// which sends the stream message get unless it is asked for a direct get (nats.go v1.55.0
// jsm.go:1304-1334), as internal/bus's KeyValue.NewestFromLeader reads a key for a conditional
// stop. Both go out under js's API prefix, within ctx, or within js's default timeout where ctx
// carries no deadline.
func readSession(ctx context.Context, js jetstream.JetStream, sid, op string) ([]PresenceEntry, error) {
	if !native.ValidSessionID(sid) {
		return nil, &Refused{Op: op, Err: fmt.Errorf("%q is not a session id of the native path", sid)}
	}
	options := js.Options()
	if _, bounded := ctx.Deadline(); !bounded && options.DefaultTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, options.DefaultTimeout)
		defer cancel()
	}
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(options)
	subjects, err := sessionSubjects(ctx, conn, prefix, keyPrefix+sid+".*")
	if err != nil {
		return nil, failure(op+": read the session's keys from the stream's leader", err, conn, before)
	}
	legacy, err := conn.JetStream(nats.APIPrefix(prefix))
	if err != nil {
		return nil, failure(op, err, conn, before)
	}
	entries := make([]PresenceEntry, 0, len(subjects))
	for _, subject := range subjects {
		key := strings.TrimPrefix(subject, keyPrefix)
		message, err := legacy.GetLastMsg(presenceStream, subject, nats.Context(ctx))
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			continue
		case err != nil:
			return nil, failure(op+": read "+key+" from the stream's leader", err, conn, before)
		case message.Header.Get(kvOperationHeader) != "":
			continue
		}
		id, missing, ok := instanceOf(sid, key)
		if !ok {
			return nil, &Refused{Op: op, Err: fmt.Errorf("the bucket holds the key %s, which is no presence key of %s", key, sid)}
		}
		entries = append(entries, PresenceEntry{ClientInstanceID: id, InstanceMissing: missing, Revision: message.Sequence, StoredAt: message.Time})
	}
	slices.SortFunc(entries, func(a, b PresenceEntry) int { return cmp.Compare(a.Revision, b.Revision) })
	return entries, nil
}

// apiPrefix is the JetStream API prefix js's requests go out under: its domain's, its own prefix,
// or the default, as jetstream.New, NewWithDomain and NewWithAPIPrefix set it.
func apiPrefix(options jetstream.JetStreamOptions) string {
	switch {
	case options.Domain != "":
		return "$JS." + options.Domain + ".API."
	case options.APIPrefix != "":
		return strings.TrimSuffix(options.APIPrefix, ".") + "."
	}
	return jetstream.DefaultAPIPrefix
}

// streamInfoPage is the part of one page of a stream info answer the read takes: the refusal, the
// leader of the stream's group, the subjects of the page and how many the filter matches in all.
type streamInfoPage struct {
	Error   *jetstream.APIError `json:"error"`
	Total   int                 `json:"total"`
	Cluster *struct {
		Leader string `json:"leader"`
	} `json:"cluster"`
	State struct {
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

// errNoLeader is a page of the stream info that names no leader of the stream.
var errNoLeader = errors.New("a page of the presence stream's info names no leader")

// sessionSubjects are the subjects of the presence stream that filter matches, sorted, from one
// stream info page after another until every subject the stream counts is read. A page the stream
// refused is its refusal, and a page that names no leader, or adds no subject while the count is
// not reached, is a failed read.
func sessionSubjects(ctx context.Context, conn *nats.Conn, prefix, filter string) ([]string, error) {
	request := prefix + "STREAM.INFO." + presenceStream
	seen := map[string]bool{}
	for {
		body, err := json.Marshal(struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, len(seen)})
		if err != nil {
			return nil, err
		}
		reply, err := conn.RequestWithContext(ctx, request, body)
		if err != nil {
			return nil, err
		}
		var page streamInfoPage
		if err := json.Unmarshal(reply.Data, &page); err != nil {
			return nil, fmt.Errorf("decode a page of the presence stream's info: %w", err)
		}
		switch {
		case page.Error != nil:
			return nil, page.Error
		case page.Cluster == nil || page.Cluster.Leader == "":
			return nil, errNoLeader
		}
		added := 0
		for subject := range page.State.Subjects {
			if !seen[subject] {
				seen[subject] = true
				added++
			}
		}
		if len(seen) >= page.Total {
			break
		}
		if added == 0 {
			return nil, fmt.Errorf("a page of the presence stream's info at offset %d of %d subjects names no new subject", len(seen), page.Total)
		}
	}
	subjects := make([]string, 0, len(seen))
	for subject := range seen {
		subjects = append(subjects, subject)
	}
	slices.Sort(subjects)
	return subjects, nil
}

// instanceOf is the client instance key names as a presence key of session sid
// (native.PresenceKey): the id whose base64url encoding without padding is the key's last token,
// or none, missing, for the token a client that sent no id has. ok is false for a key that is no
// presence key of sid, one whose token is no canonical encoding of an id PresenceKey takes.
func instanceOf(sid, key string) (id string, missing, ok bool) {
	token, found := strings.CutPrefix(key, sid+".")
	if !found {
		return "", false, false
	}
	if token == native.PresenceMissingInstance {
		return "", true, true
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) == 0 {
		return "", false, false
	}
	if canonical, err := native.PresenceKey(sid, string(raw)); err != nil || canonical != key {
		return "", false, false
	}
	return string(raw), false, true
}
