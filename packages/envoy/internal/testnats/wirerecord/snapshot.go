//go:build unix

package wirerecord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// StreamSnapshot is one stream as JetStream answered for it (Info: its identity in its config's
// metadata, its creation time, its whole config, its sequences and counts), the subject of each
// message it holds, and its durables.
type StreamSnapshot struct {
	Name string          `json:"name"`
	Info json.RawMessage `json:"info"`
	// Messages lets CompareStore tell a message a filtered durable never had to deliver from one a
	// floor passed without a delivery.
	Messages  []StoredMessage    `json:"messages"`
	Consumers []ConsumerSnapshot `json:"consumers"`
}

// StoredMessage is one message a stream holds, by its sequence.
type StoredMessage struct {
	Seq     uint64 `json:"seq"`
	Subject string `json:"subject"`
}

// ConsumerSnapshot is one durable consumer as JetStream answered for it (Info: its config, the
// deliver subject among it, its creation time, its delivered position, ack floor and pending
// count). An ephemeral consumer, whose config names no durable, is no part of a snapshot: it has a
// name of its own each time a program makes it, and goes with the program.
type ConsumerSnapshot struct {
	Name string          `json:"name"`
	Info json.RawMessage `json:"info"`
}

// Snapshot reads every stream of the account conn reaches, the subject of each message it holds,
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
		read := StreamSnapshot{Name: name, Messages: []StoredMessage{}, Consumers: []ConsumerSnapshot{}}
		if read.Info, err = json.Marshal(info); err != nil {
			return StoreSnapshot{}, fmt.Errorf("write the info of %s: %w", name, err)
		}
		for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
			message, err := stream.GetMsg(ctx, seq)
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				return StoreSnapshot{}, fmt.Errorf("read message %d of %s: %w", seq, name, err)
			}
			read.Messages = append(read.Messages, StoredMessage{Seq: seq, Subject: message.Subject})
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
// omitted; creation times and generated inboxes use their separate run-local renaming rules.
func ProjectionPaths() map[string][]string {
	return map[string][]string{
		"STREAM.INFO":   {"ts", "cluster", "state.first_ts", "state.last_ts"},
		"CONSUMER.INFO": {"ts", "cluster", "delivered.last_active", "ack_floor.last_active"},
	}
}

// CompareStore answers how three reads of one store differ in ways a restart may not make, or
// nothing: before (x0), the store before the base programs stopped; base (xb), a copy of that store
// after the base programs started again on it; and head (x1), the store after the head programs
// started on it, with start, the head's transcript of its start before x1 was read.
//
// x1 must equal xb in every stream and consumer field except ProjectionPaths and creation times,
// with generated inboxes compared by consistent renaming, so a last sequence and a pending count may
// move only as the base's own start moves them, and a durable both builds create again at their
// start must have the same settings and start sequence on both. Each durable the base keeps (its
// creation time the same in x0 and xb) must also keep, in x1, x0's stream identity and config, its
// own creation time and settings, and a first sequence, delivered position and ack floor no lower,
// and its delivered position and ack floor may pass only sequences start shows the head delivered
// and acknowledged with +ACK.
func CompareStore(before, base, head StoreSnapshot, start Capture) []Difference {
	differences := compareBindings(head, start)
	differ := func(where, format string, args ...any) {
		differences = append(differences, Difference{Where: where, What: fmt.Sprintf(format, args...)})
	}
	baseView, headView := storeView(base), storeView(head)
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
				differ(where, "%s: xb %s, x1 %s", path.name, path.base, path.head)
			}
		}
	}
	deliveries := deliveriesIn(start)
	beforeStreams, baseStreams, headStreams := streamsByName(before), streamsByName(base), streamsByName(head)
	checkedStreams := map[string]bool{}
	for _, earlier := range before.Streams {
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
			for _, path := range differingPaths("config", renamedInboxes(field(consumer.Info, "config")), renamedInboxes(field(headConsumer.Info, "config"))) {
				differ(where, "%s: x0 %s, x1 %s", path.name, path.base, path.head)
			}
			if now.Delivered.Stream < was.Delivered.Stream {
				differ(where, "delivered sequence %d went back to %d", was.Delivered.Stream, now.Delivered.Stream)
			}
			if now.AckFloor.Stream < was.AckFloor.Stream {
				differ(where, "ack floor %d went back to %d", was.AckFloor.Stream, now.AckFloor.Stream)
			}
			stream := headStreams[earlier.Name]
			for _, check := range []struct {
				what     string
				from, to uint64
			}{{"delivered position", was.Delivered.Stream, now.Delivered.Stream}, {"ack floor", was.AckFloor.Stream, now.AckFloor.Stream}} {
				for seq := check.from + 1; seq > check.from && seq <= check.to; seq++ {
					if !deliveries[earlier.Name+"/"+consumer.Name][seq] {
						differ(where, "the %s passes message %d, which the head's transcript shows no delivery and +ACK of", check.what, seq)
					}
				}
			}
			if checkedStreams[earlier.Name] {
				continue
			}
			checkedStreams[earlier.Name] = true
			streamWhere := "stream " + earlier.Name
			for _, path := range differingPaths("config", field(beforeStreams[earlier.Name].Info, "config"), field(stream.Info, "config")) {
				differ(streamWhere, "%s: x0 %s, x1 %s", path.name, path.base, path.head)
			}
			if wasStream, nowStream := streamInfo(beforeStreams[earlier.Name]), streamInfo(stream); nowStream.State.FirstSeq < wasStream.State.FirstSeq {
				differ(streamWhere, "first sequence %d went back to %d", wasStream.State.FirstSeq, nowStream.State.FirstSeq)
			}
		}
	}
	return differences
}

// storeView is snapshot as CompareStore compares two copies: each stream's and each consumer's
// info, by "stream <name>" and "consumer <stream>/<name>", without its run-local fields, and with
// each generated inbox renamed by its first appearance in that order.
func storeView(snapshot StoreSnapshot) map[string]any {
	view := map[string]any{}
	renaming := map[string]string{}
	for _, stream := range snapshot.Streams {
		view["stream "+stream.Name] = renamedWith(withoutLocal("", decodedJSON(stream.Info), ProjectionPaths()["STREAM.INFO"]), renaming)
		for _, consumer := range stream.Consumers {
			view["consumer "+stream.Name+"/"+consumer.Name] = renamedWith(withoutLocal("", decodedJSON(consumer.Info), ProjectionPaths()["CONSUMER.INFO"]), renaming)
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

func withoutLocal(prefix string, value any, omitted []string) any {
	object, ok := value.(map[string]any)
	if !ok {
		return value
	}
	kept := map[string]any{}
	for name, each := range object {
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		if path != "created" && !slices.Contains(omitted, path) {
			kept[name] = withoutLocal(path, each, omitted)
		}
	}
	return kept
}

func renamedInboxes(value any) any { return renamedWith(value, map[string]string{}) }

// renamedWith is value with each _INBOX. subject renamed <inbox#n> by its first appearance, map
// keys taken in order, so two values whose inboxes differ only by a consistent renaming are equal.
func renamedWith(value any, renaming map[string]string) any {
	switch value := value.(type) {
	case map[string]any:
		renamed := make(map[string]any, len(value))
		for _, name := range slices.Sorted(maps.Keys(value)) {
			renamed[name] = renamedWith(value[name], renaming)
		}
		return renamed
	case []any:
		renamed := make([]any, len(value))
		for i, each := range value {
			renamed[i] = renamedWith(each, renaming)
		}
		return renamed
	case string:
		if !strings.HasPrefix(value, "_INBOX.") {
			return value
		}
		if _, ok := renaming[value]; !ok {
			renaming[value] = "_INBOX.<inbox#" + strconv.Itoa(len(renaming)+1) + ">"
		}
		return renaming[value]
	}
	return value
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
