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
	"sync"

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
//     with last_by_subj, which only the stream's leader answers (server/jetstream_api.go:3956-3959),
//     leaderGetsInFlight of them at a time (leaderMessages). A key whose last message is a delete or
//     purge marker, or which holds none any more, holds no entry.
//
// The stream info is a request of this package's own, since nats.go's stream info gathers every
// page and keeps only the last page's cluster; the message get is nats.go's legacy GetLastMsg,
// which sends the stream message get unless it is asked for a direct get (nats.go v1.55.0
// jsm.go:1304-1334), as internal/bus's KeyValue.NewestFromLeader reads a key for a conditional
// stop. Both go out under js's API prefix, within ctx, or within js's default timeout where ctx
// carries no deadline.
func readSession(ctx context.Context, js jetstream.JetStream, sid, op string) ([]PresenceEntry, error) {
	if !native.ValidNativeSessionID(sid) {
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
	messages, err := leaderMessages(ctx, legacy, subjects)
	if err != nil {
		return nil, failure(op, err, conn, before)
	}
	entries := make([]PresenceEntry, 0, len(subjects))
	for i, message := range messages {
		if message == nil || message.Header.Get(kvOperationHeader) != "" {
			continue
		}
		key := strings.TrimPrefix(subjects[i], keyPrefix)
		id, missing, ok := instanceOf(sid, key)
		if !ok {
			return nil, &Refused{Op: op, Err: fmt.Errorf("the bucket holds the key %s, which is no presence key of %s", key, sid)}
		}
		entries = append(entries, PresenceEntry{ClientInstanceID: id, InstanceMissing: missing, Revision: message.Sequence, StoredAt: message.Time})
	}
	slices.SortFunc(entries, func(a, b PresenceEntry) int { return cmp.Compare(a.Revision, b.Revision) })
	return entries, nil
}

// leaderGetsInFlight is how many leader message gets one read keeps in flight: one after another a
// session of many keys pays a round trip for each, and a small bound adds no burst its leader feels.
const leaderGetsInFlight = 32

// leaderMessages is the last message of each of subjects, read from the presence stream's leader
// by one stream message get each (legacy's GetLastMsg), at most leaderGetsInFlight at a time, at
// the index of its subject whatever order the answers come in, and nil for a subject that holds no
// message any more. The first get that fails ends the read: the gets in flight are cancelled, no
// more are sent, and that failure, naming its key, is the answer. So is the end of ctx before every
// get was sent. Every goroutine it starts has returned when it returns.
func leaderMessages(ctx context.Context, legacy nats.JetStreamContext, subjects []string) ([]*nats.RawStreamMsg, error) {
	messages := make([]*nats.RawStreamMsg, len(subjects))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		gets   sync.WaitGroup
		once   sync.Once
		failed error
	)
	fail := func(err error) {
		once.Do(func() {
			failed = err
			cancel()
		})
	}
	next := make(chan int)
	for range min(leaderGetsInFlight, len(subjects)) {
		gets.Add(1)
		go func() {
			defer gets.Done()
			for i := range next {
				message, err := legacy.GetLastMsg(presenceStream, subjects[i], nats.Context(ctx))
				switch {
				case errors.Is(err, nats.ErrMsgNotFound):
				case err != nil:
					fail(fmt.Errorf("read %s from the stream's leader: %w", strings.TrimPrefix(subjects[i], keyPrefix), err))
				default:
					messages[i] = message
				}
			}
		}()
	}
	for i := range subjects {
		select {
		case next <- i:
			continue
		case <-ctx.Done():
		}
		fail(ctx.Err())
		break
	}
	close(next)
	gets.Wait()
	if failed != nil {
		return nil, failed
	}
	return messages, nil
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
// leader of the stream's group, the page's subjects, and the paging the server set on it, the
// offset it answered from, the most subjects it puts on a page and how many the filter matches in
// all. The server sets the limit itself (JSMaxSubjectDetails, 100,000 in nats-server v2.15.1
// server/jetstream_api.go:495) and takes no limit from the request.
type streamInfoPage struct {
	Error   *jetstream.APIError `json:"error"`
	Total   int                 `json:"total"`
	Offset  int                 `json:"offset"`
	Limit   int                 `json:"limit"`
	Cluster *struct {
		Leader string `json:"leader"`
	} `json:"cluster"`
	State struct {
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

// errNoLeader is a page of the stream info that names no leader of the stream.
var errNoLeader = errors.New("a page of the presence stream's info names no leader")

// sessionSubjects are the subjects of the presence stream that filter matches, sorted. The server
// answers them a page at a time, sorted, each page the subjects from the offset it was asked for to
// at most its limit past it (server/jetstream_api.go:2205-2245), so a session's live key can sort
// past a first page of its delete markers. The read asks page after page, each from the offset the
// pages before it reached, until it has read the total the server counts. A page the stream
// refused is its refusal. Anything short of the whole enumeration is a failed read, never fewer
// keys: a page that names no leader, answers another offset than the one asked, counts another
// total than the pages before it, or holds other than its limit or the rest of the total, and an
// enumeration whose distinct subjects are not the total.
func sessionSubjects(ctx context.Context, conn *nats.Conn, prefix, filter string) ([]string, error) {
	request := prefix + "STREAM.INFO." + presenceStream
	seen := map[string]bool{}
	total := -1
	for offset := 0; ; {
		body, err := json.Marshal(struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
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
		held := len(page.State.Subjects)
		switch {
		case page.Error != nil:
			return nil, page.Error
		case page.Cluster == nil || page.Cluster.Leader == "":
			return nil, errNoLeader
		case offset == 0 && page.Total == 0 && held == 0:
			// The filter matches no subject, for which the server sets no paging at all.
			return nil, nil
		case page.Offset != offset:
			return nil, fmt.Errorf("the presence stream's info asked from offset %d answered from offset %d", offset, page.Offset)
		case total >= 0 && page.Total != total:
			return nil, fmt.Errorf("the presence stream's info counted %d subjects, then %d at offset %d", total, page.Total, offset)
		case page.Limit <= 0 || held != min(page.Limit, page.Total-offset):
			return nil, fmt.Errorf("the presence stream's info at offset %d of %d subjects, a page of at most %d, holds %d", offset, page.Total, page.Limit, held)
		}
		total = page.Total
		for subject := range page.State.Subjects {
			seen[subject] = true
		}
		offset += held
		if offset >= total {
			break
		}
	}
	if len(seen) != total {
		return nil, fmt.Errorf("the presence stream's info named %d distinct subjects of the %d it counts", len(seen), total)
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
