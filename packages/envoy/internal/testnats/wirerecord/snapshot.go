//go:build unix

package wirerecord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// StoreSnapshot is a read of every stream of a store and of every durable consumer of each, each
// list in name order.
type StoreSnapshot struct {
	Streams []StreamSnapshot `json:"streams"`
}

// StreamSnapshot retains the complete server response beside the durable consumer responses.
type StreamSnapshot struct {
	Name      string             `json:"name"`
	Info      json.RawMessage    `json:"info"`
	Consumers []ConsumerSnapshot `json:"consumers"`
}

// ConsumerSnapshot is one durable consumer as JetStream answered for it (Info: its config, the
// deliver subject among it, its creation time, its delivered position, ack floor and pending
// count). An ephemeral consumer, whose config names no durable, is no part of a snapshot: it has a
// name of its own each time a program makes it, and goes with the program.
type ConsumerSnapshot struct {
	Name string          `json:"name"`
	Info json.RawMessage `json:"info"`
}

// Snapshot reads every stream of the account conn reaches
// and every durable consumer of each.
func Snapshot(ctx context.Context, conn *natsgo.Conn) (StoreSnapshot, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return StoreSnapshot{}, fmt.Errorf("open JetStream: %w", err)
	}
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	if err := names.Err(); err != nil {
		return StoreSnapshot{}, fmt.Errorf("list the streams: %w", err)
	}
	slices.Sort(streams)
	snapshot := StoreSnapshot{Streams: []StreamSnapshot{}}
	for _, name := range streams {
		stream, err := js.Stream(ctx, name)
		if err != nil {
			return StoreSnapshot{}, fmt.Errorf("read the stream %s: %w", name, err)
		}
		info := stream.CachedInfo()
		read := StreamSnapshot{Name: name, Consumers: []ConsumerSnapshot{}}
		if read.Info, err = json.Marshal(info); err != nil {
			return StoreSnapshot{}, fmt.Errorf("write the info of %s: %w", name, err)
		}
		consumers := stream.ListConsumers(ctx)
		for consumer := range consumers.Info() {
			if consumer.Config.Durable == "" {
				continue
			}
			durable := ConsumerSnapshot{Name: consumer.Name}
			if durable.Info, err = json.Marshal(consumer); err != nil {
				return StoreSnapshot{}, fmt.Errorf("write the info of %s/%s: %w", name, consumer.Name, err)
			}
			read.Consumers = append(read.Consumers, durable)
		}
		if err := consumers.Err(); err != nil {
			return StoreSnapshot{}, fmt.Errorf("list the consumers of %s: %w", name, err)
		}
		slices.SortFunc(read.Consumers, func(a, b ConsumerSnapshot) int { return strings.Compare(a.Name, b.Name) })
		snapshot.Streams = append(snapshot.Streams, read)
	}
	return snapshot, nil
}

// ProjectionPaths lists response observations, not stored configuration. These paths alone are
// omitted, "[]" naming each element of an array; creation times and generated inboxes use their
// separate run-local renaming rules.
func ProjectionPaths() map[string][]string {
	return map[string][]string{
		"STREAM.INFO":   {"ts", "cluster", "state.first_ts", "state.last_ts", "sources[].active"},
		"CONSUMER.INFO": {"ts", "cluster", "delivered.last_active", "ack_floor.last_active"},
	}
}

// CompareStore answers how three reads of one store differ in ways a restart may not make, or
// nothing: before (x0), the store before the base programs stopped; base (xb), a copy of that store
// after the base programs started again on it; and head (x1), the store after the head programs
// started on it, with starts, the restart transcripts and the leader's reads past xb's last sequence.
//
// x1 must equal xb except ProjectionPaths, consistently renamed creation times and bound delivery
// inboxes, and the head commit's own announcement proven by both transcripts and a leader read.
// Every durable the base keeps must still keep x0's settings, creation time and stream identity;
// its delivered position and ack floor may pass only sequences the head delivered and +ACKed, and
// sequences a leader read shows on a subject the durable's filter does not take.
func CompareStore(before, base, head StoreSnapshot, starts StoreStarts) []Difference {
	start := starts.Head
	differences := compareBindings(head, start)
	differ := func(where, format string, args ...any) {
		differences = append(differences, Difference{Where: where, What: fmt.Sprintf(format, args...)})
	}
	bound := recordedDeliverInboxes(head, start)
	baseView, headView, beforeView := storeView(base, bound), storeView(head, bound), storeView(before, bound)
	deliveries := deliveriesIn(start)
	stored := storedSubjects(starts.Stored, starts.Reads)
	announcement, refusals := accountedAnnouncement(base, head, starts)
	differences = append(differences, refusals...)
	accounted := announcement.expect(baseView, base, deliveries)
	for _, where := range unionKeys(baseView, headView) {
		b, inBase := baseView[where]
		h, inHead := headView[where]
		switch {
		case !inHead:
			differ(where, "is in xb and not in x1")
		case !inBase:
			differ(where, "is in x1 and not in xb")
		default:
			for _, path := range differingPaths("", b, h) {
				if original, ok := accounted[where][path.name]; ok {
					differ(where, "%s: xb %s and the accounted announcement make %s, x1 %s", path.name, original, path.base, path.head)
				} else {
					differ(where, "%s: xb %s, x1 %s", path.name, path.base, path.head)
				}
			}
		}
	}
	baseStreams, headStreams := streamsByName(base), streamsByName(head)
	for _, earlier := range before.Streams {
		stream, present := headStreams[earlier.Name]
		if !present {
			differ("stream "+earlier.Name, "is in x0 and not in x1")
			continue
		}
		wasStream, nowStream := streamInfo(earlier), streamInfo(stream)
		if !wasStream.Created.Equal(nowStream.Created) {
			differ("stream "+earlier.Name, "creation time changed from x0: %s became %s", wasStream.Created, nowStream.Created)
		}
		for _, path := range differingPaths("config", field(earlier.Info, "config"), field(stream.Info, "config")) {
			differ("stream "+earlier.Name, "%s: x0 %s, x1 %s", path.name, path.base, path.head)
		}
		if nowStream.State.FirstSeq < wasStream.State.FirstSeq {
			differ("stream "+earlier.Name, "first sequence %d went back to %d", wasStream.State.FirstSeq, nowStream.State.FirstSeq)
		}
		for _, consumer := range earlier.Consumers {
			where := "consumer " + earlier.Name + "/" + consumer.Name
			was := consumerInfo(consumer)
			baseConsumer, ok := findConsumer(baseStreams, earlier.Name, consumer.Name)
			if !ok {
				continue
			}
			headConsumer, inHead := findConsumer(headStreams, earlier.Name, consumer.Name)
			if !consumerInfo(baseConsumer).Created.Equal(was.Created) {
				if inHead && consumerInfo(headConsumer).Created.Equal(was.Created) {
					differ(where, "the base creates it again at its start, and the head keeps it")
				}
				continue
			}
			if !inHead {
				differ(where, "the base keeps it, and x1 does not hold it")
				continue
			}
			now := consumerInfo(headConsumer)
			if !now.Created.Equal(was.Created) {
				differ(where, "created again by the head, which the base keeps: created %s, then %s", was.Created, now.Created)
			}
			for _, path := range differingPaths("config", beforeView[where].(map[string]any)["config"], headView[where].(map[string]any)["config"]) {
				differ(where, "%s: x0 %s, x1 %s", path.name, path.base, path.head)
			}
			if now.Delivered.Stream < was.Delivered.Stream {
				differ(where, "delivered sequence %d went back to %d", was.Delivered.Stream, now.Delivered.Stream)
			}
			if now.AckFloor.Stream < was.AckFloor.Stream {
				differ(where, "ack floor %d went back to %d", was.AckFloor.Stream, now.AckFloor.Stream)
			}
			for _, check := range []struct {
				what     string
				from, to uint64
			}{{"delivered position", was.Delivered.Stream, now.Delivered.Stream}, {"ack floor", was.AckFloor.Stream, now.AckFloor.Stream}} {
				for seq := check.from + 1; seq > check.from && seq <= check.to; seq++ {
					if deliveries[earlier.Name+"/"+consumer.Name][seq] {
						continue
					}
					subject, read := stored[earlier.Name][seq]
					switch {
					case !read:
						differ(where, "the %s passes message %d, which the head's transcript shows no delivery and +ACK of and no leader read shows", check.what, seq)
					case takes(was.Config, subject):
						differ(where, "the %s passes message %d on %s, which its filter takes and the head's transcript shows no delivery and +ACK of", check.what, seq, subject)
					}
				}
			}
		}
	}
	return differences
}

// Only root creation fields share the creation-time renaming. Configuration and metadata literals
// are not run-local merely because their spelling resembles a timestamp or an inbox.
func storeView(snapshot StoreSnapshot, bound map[string]bool) map[string]any {
	view := map[string]any{}
	creations, inboxes := map[string]string{}, map[string]string{}
	project := func(raw json.RawMessage, paths []string) map[string]any {
		value, _ := withoutLocal("", decodedJSON(raw), paths).(map[string]any)
		if created, ok := value["created"].(string); ok {
			if _, seen := creations[created]; !seen {
				creations[created] = "<created#" + strconv.Itoa(len(creations)+1) + ">"
			}
			value["created"] = creations[created]
		}
		return value
	}
	paths := ProjectionPaths()
	for _, stream := range snapshot.Streams {
		view["stream "+stream.Name] = project(stream.Info, paths["STREAM.INFO"])
		for _, consumer := range stream.Consumers {
			key := "consumer " + stream.Name + "/" + consumer.Name
			info := project(consumer.Info, paths["CONSUMER.INFO"])
			if config, ok := info["config"].(map[string]any); ok && bound[key] {
				if subject, ok := config["deliver_subject"].(string); ok && strings.HasPrefix(subject, "_INBOX.") {
					config["deliver_subject"] = renamedDeliveryInbox(subject, inboxes)
				}
			}
			view[key] = info
		}
	}
	return view
}

func decodedJSON(raw json.RawMessage) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return string(raw)
	}
	return value
}

func field(raw json.RawMessage, name string) any {
	value, _ := decodedJSON(raw).(map[string]any)
	return value[name]
}

// stateWhenNegative are the omitted paths whose negative value is a state, not a reading: a stream
// source's active is the time since its last activity, or -1 while the server has never heard from
// the source (nats-server v2.15.1 sourceInfo), so a -1 stays compared.
var stateWhenNegative = []string{"sources[].active"}

func withoutLocal(prefix string, value any, omitted []string) any {
	switch value := value.(type) {
	case map[string]any:
		kept := map[string]any{}
		for name, each := range value {
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			if slices.Contains(omitted, path) && !(slices.Contains(stateWhenNegative, path) && negative(each)) {
				continue
			}
			kept[name] = withoutLocal(path, each, omitted)
		}
		return kept
	case []any:
		kept := make([]any, len(value))
		for i, each := range value {
			kept[i] = withoutLocal(prefix+"[]", each, omitted)
		}
		return kept
	}
	return value
}

func negative(value any) bool {
	number, ok := value.(json.Number)
	return ok && strings.HasPrefix(number.String(), "-")
}

func renamedDeliveryInbox(subject string, renaming map[string]string) string {
	tokens := strings.Split(subject, ".")
	for i := 1; i < len(tokens); i++ {
		token := tokens[i]
		if token == "*" || token == ">" {
			continue
		}
		if _, ok := renaming[token]; !ok {
			renaming[token] = "<inbox#" + strconv.Itoa(len(renaming)+1) + ">"
		}
		tokens[i] = renaming[token]
	}
	return strings.Join(tokens, ".")
}

type differingPath struct {
	name, base, head string
}

// differingPaths are the paths below name at which before and after hold different values.
func differingPaths(name string, before, after any) []differingPath {
	beforeObject, beforeIsObject := before.(map[string]any)
	afterObject, afterIsObject := after.(map[string]any)
	if beforeIsObject && afterIsObject {
		var paths []differingPath
		for _, key := range unionKeys(beforeObject, afterObject) {
			path := key
			if name != "" {
				path = name + "." + key
			}
			paths = append(paths, differingPaths(path, beforeObject[key], afterObject[key])...)
		}
		return paths
	}
	if reflect.DeepEqual(before, after) {
		return nil
	}
	return []differingPath{{name: name, base: encodedValue(before), head: encodedValue(after)}}
}

func encodedValue(value any) string {
	if value == nil {
		return "absent"
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

func streamsByName(snapshot StoreSnapshot) map[string]StreamSnapshot {
	streams := make(map[string]StreamSnapshot, len(snapshot.Streams))
	for _, stream := range snapshot.Streams {
		streams[stream.Name] = stream
	}
	return streams
}

func findConsumer(streams map[string]StreamSnapshot, stream, name string) (ConsumerSnapshot, bool) {
	for _, consumer := range streams[stream].Consumers {
		if consumer.Name == name {
			return consumer, true
		}
	}
	return ConsumerSnapshot{}, false
}

func consumerInfo(consumer ConsumerSnapshot) jetstream.ConsumerInfo {
	var info jetstream.ConsumerInfo
	_ = json.Unmarshal(consumer.Info, &info)
	return info
}

func streamInfo(stream StreamSnapshot) jetstream.StreamInfo {
	var info jetstream.StreamInfo
	_ = json.Unmarshal(stream.Info, &info)
	return info
}

// storedSubjects are the subjects leader reads found, by stream and sequence.
func storedSubjects(reads ...LeaderReads) map[string]map[uint64]string {
	subjects := map[string]map[uint64]string{}
	for _, read := range reads {
		for _, answer := range read.Reads {
			message, ok := readMessage(answer.Response)
			if !ok {
				continue
			}
			if subjects[read.Stream] == nil {
				subjects[read.Stream] = map[uint64]string{}
			}
			subjects[read.Stream][message.Sequence] = message.Subject
		}
	}
	return subjects
}

// deliveries are the messages a transcript shows JetStream delivered to each durable, by
// "<stream>/<durable>" and stream sequence, each with whether the program acknowledged it.
type deliveries map[string]map[uint64]bool

// A sequence is proven only by a delivery and its own +ACK in the same program's transcript.
func deliveriesIn(capture Capture) deliveries {
	delivered := deliveries{}
	replies := map[string]struct {
		key string
		seq uint64
	}{}
	for program, operations := range capture.Programs {
		for _, operation := range operations {
			if operation.Direction != "server" || !strings.HasPrefix(operation.Reply, "$JS.ACK.") {
				continue
			}
			tokens := strings.Split(operation.Reply, ".")
			if len(tokens) != 9 {
				continue
			}
			seq, err := strconv.ParseUint(tokens[5], 10, 64)
			if err != nil {
				continue
			}
			key := tokens[2] + "/" + tokens[3]
			if delivered[key] == nil {
				delivered[key] = map[uint64]bool{}
			}
			if _, ok := delivered[key][seq]; !ok {
				delivered[key][seq] = false
			}
			replies[program+"\x00"+operationKey(operation.Connection, operation.Reply)] = struct {
				key string
				seq uint64
			}{key, seq}
		}
	}
	for program, operations := range capture.Programs {
		for _, operation := range operations {
			reply, ok := replies[program+"\x00"+operationKey(operation.Connection, operation.Subject)]
			if operation.Direction == "client" && ok && operation.Payload == "+ACK" {
				delivered[reply.key][reply.seq] = true
			}
		}
	}
	return delivered
}

func unionKeys[T any](a, b map[string]T) []string {
	keys := map[string]bool{}
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return slices.Sorted(maps.Keys(keys))
}
