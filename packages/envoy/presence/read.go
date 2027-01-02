package presence

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	presenceStream = "KV_" + native.PresenceBucket
	keyPrefix      = "$KV." + native.PresenceBucket + "."
)

const kvOperationHeader = "KV-Operation"

// readSession reads each key of the session at the stream's leader. A session that changes its process
// stores the new process's record before the old one's is stopped. So where a key was stopped, or left,
// after the keys were listed, the session may hold a newer record under a key that the list does not
// name, or that was read before it was stored: the keys are listed again, and each is read again. A
// marker up to the list's last sequence calls for no new list, since the stream's info takes that
// sequence before it takes the keys. It answers the entries that it read beside an error about another
// key, since a stop needs the stopped process's own record alone.
func readSession(ctx context.Context, js jetstream.JetStream, sid, op string) (entries []PresenceEntry, last time.Time, err error) {
	if !native.ValidNativeSessionID(sid) {
		return nil, last, &Refused{Op: op, Err: fmt.Errorf("%q is not a session id of the native path", sid)}
	}
	entries = []PresenceEntry{}
	err = eachListing(ctx, js, sid, op, func(ctx context.Context, legacy nats.JetStreamContext, subjects []string, listedTo uint64) (unread []string, stoppedSince bool, err error) {
		messages, err := leaderMessages(ctx, legacy, subjects)
		if err != nil {
			return nil, false, err
		}
		entries, last = []PresenceEntry{}, time.Time{}
		for i, message := range messages {
			if message == nil {
				unread = append(unread, subjects[i])
				continue
			}
			if message.Time.After(last) {
				last = message.Time
			}
			if entry, ok := entryOf(message); ok {
				entries = append(entries, entry)
			} else if message.Sequence > listedTo {
				stoppedSince = true
			}
		}
		return unread, stoppedSince, nil
	})
	return entries, last, err
}

func eachListing(ctx context.Context, js jetstream.JetStream, sid, op string, reads func(ctx context.Context, legacy nats.JetStreamContext, subjects []string, listedTo uint64) (unread []string, again bool, err error)) error {
	ctx, cancel := withinDefault(bus.ShareLeaderAsks(ctx), js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	legacy, err := bus.JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		return failure(op, err, nil, nil)
	}
	var unread []string
	for {
		subjects, listedTo, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
		if err != nil {
			return failure(op+": read the session's keys from the stream's leader", err, conn, before, info)
		}
		for _, subject := range unread {
			if slices.Contains(subjects, subject) {
				return &Outage{Op: op, Err: fmt.Errorf("the stream's leader lists %s and reads no message of it: %w", strings.TrimPrefix(subject, keyPrefix), nats.ErrMsgNotFound)}
			}
		}
		again := false
		if unread, again, err = reads(ctx, legacy, subjects, listedTo); err != nil {
			return failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		if !again && len(unread) == 0 {
			return nil
		}
	}
}

func entryOf(message *nats.RawStreamMsg) (entry PresenceEntry, ok bool) {
	_, id, ok := processOf(message.Subject)
	if !ok || removed(message) {
		return PresenceEntry{}, false
	}
	entry = PresenceEntry{ClientInstanceID: id, InstanceMissing: id == "", Revision: message.Sequence, StoredAt: message.Time}
	if record, err := native.DecodePresence(message.Data); err == nil {
		entry.Record = &record
	}
	return entry, true
}

func removed(message *nats.RawStreamMsg) bool {
	return message.Header.Get(kvOperationHeader) != "" || message.Header.Get(jetstream.MarkerReasonHeader) != ""
}

func withinDefault(ctx context.Context, js jetstream.JetStream) (context.Context, context.CancelFunc) {
	timeout := js.Options().DefaultTimeout
	if _, bounded := ctx.Deadline(); bounded || timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

const leaderGetsInFlight = 32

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
				message, err := bus.AskLeader(ctx, func(ctx context.Context) (*nats.RawStreamMsg, error) {
					return bus.AskTwice(func() (*nats.RawStreamMsg, error) {
						message, err := legacy.GetLastMsg(presenceStream, subjects[i], nats.Context(ctx))
						eventline.APIError("leaderMessages", "STREAM.MSG.GET", err)
						if err != nil {
							return nil, err
						}
						return message, bus.RefuseOutside(subjects[i], message.Subject)
					})
				})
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

func apiPrefix(options jetstream.JetStreamOptions) string {
	switch {
	case options.Domain != "":
		return "$JS." + options.Domain + ".API."
	case options.APIPrefix != "":
		return strings.TrimSuffix(options.APIPrefix, ".") + "."
	}
	return jetstream.DefaultAPIPrefix
}

type streamInfoPage struct {
	Type   string              `json:"type"`
	Error  *jetstream.APIError `json:"error"`
	Total  int                 `json:"total"`
	Offset int                 `json:"offset"`
	Limit  int                 `json:"limit"`
	Config struct {
		Name     string `json:"name"`
		Replicas int    `json:"num_replicas"`
	} `json:"config"`
	Cluster *jetstream.ClusterInfo `json:"cluster"`
	State   struct {
		streamState
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

type streamState struct {
	Messages uint64 `json:"messages"`
	LastSeq  uint64 `json:"last_seq"`
}

func leaderPage(ctx context.Context, conn *nats.Conn, request, filter string, body []byte) (streamInfoPage, error) {
	return bus.AskStreamLeader(ctx, conn, func(ctx context.Context) (streamInfoPage, error) {
		return bus.AskTwice(func() (streamInfoPage, error) {
			reply, err := conn.RequestWithContext(ctx, request, body)
			if err != nil {
				return streamInfoPage{}, err
			}
			var page streamInfoPage
			if err := json.Unmarshal(reply.Data, &page); err != nil {
				return streamInfoPage{}, fmt.Errorf("decode a page of the presence stream's info: %w", err)
			}
			if err := bus.RefuseOtherStreamInfo(presenceStream, page.Type, page.Config.Name, page.Error != nil); err != nil {
				return streamInfoPage{}, err
			}
			if page.Error != nil {
				eventline.APIError("leaderPage", "STREAM.INFO", page.Error)
				return streamInfoPage{}, page.Error
			}
			return page, bus.RefuseCrossed(filter, slices.Collect(maps.Keys(page.State.Subjects))...)
		})
	}, func(page streamInfoPage) (*jetstream.ClusterInfo, int) { return page.Cluster, page.Config.Replicas })
}

func processSubjects(ctx context.Context, conn *nats.Conn, request, filter string) (subjects []string, lastSeq uint64, err error) {
	seen := map[string]bool{}
	total, pages := -1, 0
	var first streamState
	for offset := 0; total < 0 || offset < total; pages++ {
		body, err := json.Marshal(struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
		if err != nil {
			return nil, 0, err
		}
		page, err := leaderPage(ctx, conn, request, filter, body)
		if err != nil {
			return nil, 0, err
		}
		held := len(page.State.Subjects)
		switch {
		case offset == 0 && page.Total == 0 && held == 0:
			return nil, 0, nil
		case page.Offset != offset:
			return nil, 0, fmt.Errorf("the presence stream's info asked from offset %d answered from offset %d", offset, page.Offset)
		case total >= 0 && page.Total != total:
			return nil, 0, fmt.Errorf("the presence stream's info counted %d subjects, then %d at offset %d", total, page.Total, offset)
		case page.Limit <= 0 || held != min(page.Limit, page.Total-offset):
			return nil, 0, fmt.Errorf("the presence stream's info at offset %d of %d subjects, a page of at most %d, holds %d", offset, page.Total, page.Limit, held)
		}
		if total < 0 {
			total, first = page.Total, page.State.streamState
		}
		for subject := range page.State.Subjects {
			seen[subject] = true
		}
		offset += held
	}
	if len(seen) != total {
		return nil, 0, fmt.Errorf("the presence stream's info named %d distinct subjects of the %d it counts", len(seen), total)
	}
	if pages > 1 {
		after, err := leaderPage(ctx, conn, request, filter, nil)
		if err != nil {
			return nil, 0, err
		}
		if state := after.State.streamState; state != first {
			return nil, 0, fmt.Errorf("the presence stream held %d messages to sequence %d at the first page of its info and %d to sequence %d after the last, so a page may have shifted",
				first.Messages, first.LastSeq, state.Messages, state.LastSeq)
		}
	}
	subjects = make([]string, 0, len(seen))
	for subject := range seen {
		if _, _, ok := processOf(subject); ok {
			subjects = append(subjects, subject)
		}
	}
	slices.Sort(subjects)
	return subjects, first.LastSeq, nil
}

func processOf(subject string) (sid, clientInstanceID string, ok bool) {
	key := strings.TrimPrefix(subject, keyPrefix)
	sid, token, _ := strings.Cut(key, ".")
	if token != native.PresenceMissingInstance {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
		if err != nil || len(raw) == 0 {
			return "", "", false
		}
		clientInstanceID = string(raw)
	}
	if canonical, err := native.PresenceKey(sid, clientInstanceID); err != nil || canonical != key {
		return "", "", false
	}
	return sid, clientInstanceID, true
}
