//go:build unix

package wirerecord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The head commit's start announcement is the one message CompareStore accounts between xb and x1.
// A restart on a new commit announces it. The base's restart on a copy of the same state does not,
// because the copied database already records its own commit's announcement.
const (
	announcementStream  = "ENVOY_NOTIFICATIONS"
	announcementSubject = "notifications.dispatch.server.started"
	announcingProgram   = "envoy-dispatch"
	// storedSizeVersion is the nats-server whose file store counts a message's bytes as storedSize
	// does: the one packages/envoy/go.mod pins.
	storedSizeVersion = "2.15.1"
)

// announcementEventID is the event id of an announcement (internal/dispatch/startup):
// dispatch-server-started-<commit>-<seq>.
var announcementEventID = regexp.MustCompile(`^dispatch-server-started-([0-9a-f]{40})-[0-9]+$`)

// StoreStarts supplies the whole head commit passed by the driver, both restart transcripts, the
// leader's reads of every message the store held once the base programs stopped (Stored), and the
// first leader read after xb (Reads). Neither a CONNECT name alone nor a snapshot's byte delta
// proves that a stored message is the head commit's announcement.
type StoreStarts struct {
	HeadCommit string
	Base       Capture
	Head       Capture
	Stored     LeaderReads
	Reads      LeaderReads
}

// LeaderReads are a stream leader's whole answers to reads of its messages by sequence, with the
// version the server's INFO gave the connection that made them.
type LeaderReads struct {
	ServerVersion string       `json:"server_version"`
	Stream        string       `json:"stream"`
	Reads         []LeaderRead `json:"reads"`
}

// LeaderRead is one read: the request as sent and the response as the leader answered it.
type LeaderRead struct {
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response"`
}

// ReadStoredPast asks the stream leader for the first message after xb's last sequence, if x1
// holds one. A direct get may be answered by a replica, so this uses STREAM.MSG.GET instead.
func ReadStoredPast(ctx context.Context, conn *natsgo.Conn, base, head StoreSnapshot) (LeaderReads, error) {
	reads := LeaderReads{ServerVersion: conn.ConnectedServerVersion(), Stream: announcementStream, Reads: []LeaderRead{}}
	baseStream, inBase := streamsByName(base)[announcementStream]
	headStream, inHead := streamsByName(head)[announcementStream]
	if !inBase || !inHead || streamInfo(headStream).State.LastSeq <= streamInfo(baseStream).State.LastSeq {
		return reads, nil
	}
	seq := streamInfo(baseStream).State.LastSeq + 1
	request := fmt.Appendf(nil, `{"seq":%d}`, seq)
	response, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+announcementStream, request)
	if err != nil {
		return LeaderReads{}, fmt.Errorf("read message %d of %s: %w", seq, announcementStream, err)
	}
	reads.Reads = append(reads.Reads, LeaderRead{Request: request, Response: response.Data})
	return reads, nil
}

// announcement is the accounted message: its stream sequence, and the bytes the file store counts
// for it.
type announcement struct {
	seq, size uint64
}

// accountedAnnouncement is the head commit's announcement CompareStore accounts between xb and x1.
// Where the head's start transcript shows envoy-dispatch announcing and a condition of the account
// fails, it is nil with the reason. A publication to another store cannot account for anything in
// a stream whose last sequence did not advance; that stream still receives the strict comparison.
func accountedAnnouncement(base, head StoreSnapshot, starts StoreStarts) (*announcement, []Difference) {
	baseStream, inBase := streamsByName(base)[announcementStream]
	headStream, inHead := streamsByName(head)[announcementStream]
	published := announcements(starts.Head)
	if !inBase || !inHead || streamInfo(headStream).State.LastSeq <= streamInfo(baseStream).State.LastSeq || len(published) == 0 {
		return nil, nil
	}
	refuse := func(format string, args ...any) (*announcement, []Difference) {
		return nil, []Difference{{Where: "stream " + announcementStream, What: "does not account envoy-dispatch's start announcement: " + fmt.Sprintf(format, args...)}}
	}
	commit := starts.HeadCommit
	ids := map[string]bool{}
	for _, operation := range published {
		var envelope struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(operation.payload(), &envelope)
		if named := announcementEventID.FindStringSubmatch(envelope.EventID); named == nil || named[1] != commit {
			return refuse("its event id %q names no head commit %s", envelope.EventID, commit)
		}
		ids[envelope.EventID] = true
	}
	if len(ids) != 1 {
		return refuse("the head announced its commit %d times (%s)", len(ids), strings.Join(slices.Sorted(maps.Keys(ids)), ", "))
	}
	if len(announcements(starts.Base)) != 0 {
		return refuse("the base restart's transcript holds a publication on %s too", announcementSubject)
	}
	if storage := streamInfo(headStream).Config.Storage; storage != jetstream.FileStorage {
		return refuse("x1 keeps the stream in %s storage, and only nats-server's file store counts the size it is accounted by", storage)
	}
	if starts.Reads.ServerVersion != storedSizeVersion {
		return refuse("the leader reads came from nats-server %q, and the size it is accounted by is %s's", starts.Reads.ServerVersion, storedSizeVersion)
	}
	seq := streamInfo(baseStream).State.LastSeq + 1
	stored, err := leaderMessage(starts.Reads, seq)
	if err != nil {
		return refuse("%v", err)
	}
	if stored.Subject != announcementSubject || !slices.ContainsFunc(published, func(operation Operation) bool {
		return bytes.Equal(stored.Header, operation.headerBlock()) && bytes.Equal(stored.Data, operation.payload())
	}) {
		return refuse("the leader's message %d is not the publication the head's start transcript holds", seq)
	}
	return &announcement{seq: seq, size: storedSize(stored.Subject, stored.Header, stored.Data)}, nil
}

// storedSize is the bytes nats-server v2.15.1's file store counts for one message
// (fileStoreMsgSizeRaw, server/filestore.go): its record length, sequence, time, subject length,
// subject, data and hash, and the header block and its length where the message has one. STREAM.MSG.GET
// answers no size of its own.
func storedSize(subject string, header, data []byte) uint64 {
	if len(header) == 0 {
		return uint64(22 + len(subject) + len(data) + 8)
	}
	return uint64(22 + len(subject) + 4 + len(header) + len(data) + 8)
}

// announcements are envoy-dispatch's publications on the announcement subject in capture.
func announcements(capture Capture) []Operation {
	var published []Operation
	for _, operation := range capture.Programs[announcingProgram] {
		if operation.Direction == "client" && (operation.Verb == "PUB" || operation.Verb == "HPUB") && operation.Subject == announcementSubject {
			published = append(published, operation)
		}
	}
	return published
}

// storedMessage is a leader read's message, its header block and data decoded from the response's
// base64 and nothing else.
type storedMessage struct {
	Subject  string `json:"subject"`
	Sequence uint64 `json:"seq"`
	Header   []byte `json:"hdrs"`
	Data     []byte `json:"data"`
}

// leaderMessage is the message the leader answered the read of seq with.
func leaderMessage(reads LeaderReads, seq uint64) (storedMessage, error) {
	if reads.Stream != announcementStream {
		return storedMessage{}, fmt.Errorf("the leader reads are of %q, not of %s", reads.Stream, announcementStream)
	}
	for _, read := range reads.Reads {
		var request struct {
			Seq uint64 `json:"seq"`
		}
		if json.Unmarshal(read.Request, &request) != nil || request.Seq != seq {
			continue
		}
		var response struct {
			Message *storedMessage `json:"message"`
			Error   *struct {
				Code        int    `json:"code"`
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(read.Response, &response); err != nil {
			return storedMessage{}, fmt.Errorf("the leader's answer to the read of sequence %d is no JSON: %w", seq, err)
		}
		if response.Error != nil {
			return storedMessage{}, fmt.Errorf("the leader answered the read of sequence %d with %d %s", seq, response.Error.Code, response.Error.Description)
		}
		if response.Message == nil || response.Message.Sequence != seq {
			return storedMessage{}, fmt.Errorf("the leader's answer to the read of sequence %d holds no message %d", seq, seq)
		}
		return *response.Message, nil
	}
	return storedMessage{}, fmt.Errorf("no leader read of sequence %d", seq)
}

// expect moves view, xb's, by the accounted announcement, and answers each value it moved as xb
// holds it, by view key and path. The stream's message count and last sequence move by one and its
// bytes by the stored size. A matching durable's delivered position and ack floor grow by exactly
// one only where the transcript proves delivery and +ACK; otherwise only its pending count grows.
func (a *announcement) expect(view map[string]any, base StoreSnapshot, delivered deliveries) map[string]map[string]string {
	moved := map[string]map[string]string{}
	if a == nil {
		return moved
	}
	move := func(where, path string, to func(uint64) uint64) {
		object, _ := view[where].(map[string]any)
		names := strings.Split(path, ".")
		for _, name := range names[:len(names)-1] {
			object, _ = object[name].(map[string]any)
		}
		last := names[len(names)-1]
		number, _ := object[last].(json.Number)
		value, err := strconv.ParseUint(string(number), 10, 64)
		if err != nil {
			return
		}
		if moved[where] == nil {
			moved[where] = map[string]string{}
		}
		moved[where][path] = string(number)
		object[last] = json.Number(strconv.FormatUint(to(value), 10))
	}
	by := func(n uint64) func(uint64) uint64 { return func(value uint64) uint64 { return value + n } }
	stream := "stream " + announcementStream
	move(stream, "state.messages", by(1))
	move(stream, "state.last_seq", by(1))
	move(stream, "state.bytes", by(a.size))
	for _, consumer := range streamsByName(base)[announcementStream].Consumers {
		if !takes(consumerInfo(consumer).Config, announcementSubject) {
			continue
		}
		where := "consumer " + announcementStream + "/" + consumer.Name
		if !delivered[announcementStream+"/"+consumer.Name][a.seq] {
			move(where, "num_pending", by(1))
			continue
		}
		move(where, "delivered.consumer_seq", by(1))
		move(where, "delivered.stream_seq", by(1))
		move(where, "ack_floor.consumer_seq", by(1))
		move(where, "ack_floor.stream_seq", by(1))
	}
	return moved
}

// takes says whether a consumer of config is delivered messages on subject.
func takes(config jetstream.ConsumerConfig, subject string) bool {
	filters := slices.DeleteFunc(append(slices.Clone(config.FilterSubjects), config.FilterSubject), func(filter string) bool { return filter == "" })
	return len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return subjectMatches(filter, subject) })
}

// payload is the operation's payload bytes as the program sent or received them.
func (o Operation) payload() []byte {
	if o.PayloadBase64 != "" {
		decoded, _ := base64.StdEncoding.DecodeString(o.PayloadBase64)
		return decoded
	}
	return []byte(o.Payload)
}

// headerBlock is the operation's header block as it crossed the wire, or nil where it has none.
func (o Operation) headerBlock() []byte {
	if o.Header == nil {
		return nil
	}
	return []byte(strings.Join(o.Header, "\r\n") + "\r\n\r\n")
}
