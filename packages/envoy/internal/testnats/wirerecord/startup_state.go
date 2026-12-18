//go:build unix

package wirerecord

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// startupStateToken stands for a durable's delivery state in a startup consumer read that equals
// one whole state the durable passes through in the same program's startup traffic.
const startupStateToken = "<startup-state>"

// startupStateFields are the only fields of a consumer's info that a startup read may show at any
// such state; delivered holds delivered.last_active.
var startupStateFields = []string{"delivered", "ack_floor", "num_ack_pending", "num_pending", "num_redelivered"}

// startupPushBoundToken stands for a push durable's push_bound in a startup consumer read where the
// transcript leaves both true and absent possible.
const startupPushBoundToken = "<startup-push-bound>"

// startupConsumerStates replaces, in each CONSUMER.LIST or CONSUMER.INFO answer a program received
// during startup, the delivery state of a durable that program consumed during startup with
// startupStateToken, where that state is one whole state the program's startup deliveries and +ACKs
// to the durable pass through. A program can read its durable while its own startup publications
// are stored and delivered to it, so the read lands at any of those states. It also replaces the
// push_bound of a push durable the program binds at startup with startupPushBoundToken where
// replacePushBound allows. Every other field, and every read outside startup, stays as recorded.
func startupConsumerStates(capture Capture) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		deliveries := startupDeliveries(operations)
		subscriptions := startupSubscriptions(operations)
		if len(deliveries) == 0 && len(subscriptions) == 0 {
			programs[program] = operations
			continue
		}
		requests := map[string]int{}
		rewritten := make([]Operation, len(operations))
		for i, operation := range operations {
			if operation.Direction == "client" && strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.") {
				requests[operationKey(operation.Connection, operation.Reply)] = i
			}
			if operation.Step == "startup" && operation.Direction == "server" && operation.PayloadBase64 == "" {
				read := startupRead{answer: i, connection: operation.Connection, subject: operation.Subject, requests: requests}
				operation.Payload = rewriteStartupStates(operation.Payload, deliveries, subscriptions, read)
			}
			rewritten[i] = operation
		}
		programs[program] = rewritten
	}
	capture.Programs = programs
	return capture
}

// startupRead is where a startup consumer read sits in its program's record: the index of its
// answer, the connection and subject the answer arrived on, and the index of each consumer API
// request the program sent before it, by connection and reply subject.
type startupRead struct {
	answer, connection int
	subject            string
	requests           map[string]int
}

// startupSubscription is a SUB the program sent during startup: its index in the program's record
// and its connection.
type startupSubscription struct {
	index, connection int
}

// startupSubscriptions are the SUBs the program sent during startup, by subject.
func startupSubscriptions(operations []Operation) map[string][]startupSubscription {
	subscriptions := map[string][]startupSubscription{}
	for i, operation := range operations {
		if operation.Step == "startup" && operation.Direction == "client" && operation.Verb == "SUB" {
			subscriptions[operation.Subject] = append(subscriptions[operation.Subject], startupSubscription{index: i, connection: operation.Connection})
		}
	}
	return subscriptions
}

// startupDelivery is a message a durable delivered during startup: its consumer and stream
// sequences, and whether the program sent +ACK for it.
type startupDelivery struct {
	consumer, stream uint64
	acked            bool
}

// startupDeliveries are the first deliveries each durable made to the program during startup, by
// "<stream>/<durable>", in the order they came. A durable that redelivered during startup is left
// out, so its reads stay as recorded.
func startupDeliveries(operations []Operation) map[string][]startupDelivery {
	deliveries := map[string][]startupDelivery{}
	redelivered := map[string]bool{}
	type at struct {
		durable string
		index   int
	}
	replies := map[string]at{}
	for _, operation := range operations {
		if operation.Step != "startup" {
			continue
		}
		if operation.Direction == "client" && operation.Payload == "+ACK" {
			if reply, ok := replies[operationKey(operation.Connection, operation.Subject)]; ok {
				deliveries[reply.durable][reply.index].acked = true
			}
			continue
		}
		if operation.Direction != "server" || !strings.HasPrefix(operation.Reply, "$JS.ACK.") {
			continue
		}
		tokens := strings.Split(operation.Reply, ".")
		if len(tokens) != 9 {
			continue
		}
		stream, streamErr := strconv.ParseUint(tokens[5], 10, 64)
		consumer, consumerErr := strconv.ParseUint(tokens[6], 10, 64)
		if streamErr != nil || consumerErr != nil {
			continue
		}
		durable := tokens[2] + "/" + tokens[3]
		if tokens[4] != "1" {
			redelivered[durable] = true
			continue
		}
		replies[operationKey(operation.Connection, operation.Reply)] = at{durable, len(deliveries[durable])}
		deliveries[durable] = append(deliveries[durable], startupDelivery{consumer: consumer, stream: stream})
	}
	for durable := range redelivered {
		delete(deliveries, durable)
	}
	return deliveries
}

// rewriteStartupStates is payload with the delivery state of each consumer it names replaced where
// isStartupState holds and its push_bound where replacePushBound allows, or payload unchanged where
// it is no consumer read or nothing matches.
func rewriteStartupStates(payload string, deliveries map[string][]startupDelivery, subscriptions map[string][]startupSubscription, read startupRead) string {
	if !strings.Contains(payload, `"io.nats.jetstream.api.v1.consumer_`) {
		return payload
	}
	var answer map[string]any
	decoder := json.NewDecoder(strings.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&answer) != nil {
		return payload
	}
	changed := false
	switch answer["type"] {
	case "io.nats.jetstream.api.v1.consumer_list_response":
		consumers, _ := answer["consumers"].([]any)
		for _, consumer := range consumers {
			info, _ := consumer.(map[string]any)
			changed = replaceStartupState(info, deliveries) || changed
			changed = replacePushBound(info, subscriptions, read) || changed
		}
	case "io.nats.jetstream.api.v1.consumer_info_response":
		changed = replaceStartupState(answer, deliveries)
		changed = replacePushBound(answer, subscriptions, read) || changed
	}
	if !changed {
		return payload
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return payload
	}
	return string(encoded)
}

func replaceStartupState(info map[string]any, deliveries map[string][]startupDelivery) bool {
	if info == nil {
		return false
	}
	stream, _ := info["stream_name"].(string)
	name, _ := info["name"].(string)
	delivered, ok := deliveries[stream+"/"+name]
	if !ok || !isStartupState(info, delivered) {
		return false
	}
	for _, field := range startupStateFields {
		info[field] = startupStateToken
	}
	return true
}

// replacePushBound replaces info's push_bound with startupPushBoundToken where info names a push
// durable whose deliver subject the program subscribed during startup and the transcript leaves
// both values possible. The proxy records no PING or PONG, so the record cannot show which of two
// connections' operations the server handled first: true passes only where such a SUB is recorded
// before the answer, and an absent value fails only where the SUB is on the request's own
// connection, recorded before the request, on one server. A consumer's info carries a cluster only
// in a clustered JetStream, whose consumer leader learns of the interest over a route.
func replacePushBound(info map[string]any, subscriptions map[string][]startupSubscription, read startupRead) bool {
	config, _ := info["config"].(map[string]any)
	deliver, _ := config["deliver_subject"].(string)
	subscribed := subscriptions[deliver]
	if len(subscribed) == 0 {
		return false
	}
	switch bound, present := info["push_bound"]; {
	case !present:
		_, clustered := info["cluster"]
		request, requested := read.requests[operationKey(read.connection, read.subject)]
		if !clustered && requested && slices.ContainsFunc(subscribed, func(s startupSubscription) bool {
			return s.connection == read.connection && s.index < request
		}) {
			return false
		}
	case bound == true:
		if !slices.ContainsFunc(subscribed, func(s startupSubscription) bool { return s.index < read.answer }) {
			return false
		}
	default:
		return false
	}
	info["push_bound"] = startupPushBoundToken
	return true
}

// sequencePair is a consumer info's delivered or ack_floor position.
type sequencePair struct {
	consumer, stream uint64
	active           bool
}

// isStartupState reports whether info's delivery state, its fields together, is one state a fresh
// durable passes through as it stores, delivers and acknowledges deliveries in order: the first j
// delivered, the first a of those acknowledged by a +ACK the program sent, and at most the
// undelivered rest stored. A durable whose first delivery is not its first consumer sequence, or
// whose deliveries skip one, existed before startup and matches nothing.
func isStartupState(info map[string]any, deliveries []startupDelivery) bool {
	for i, delivery := range deliveries {
		if delivery.consumer != uint64(i+1) {
			return false
		}
	}
	acked := 0
	for acked < len(deliveries) && deliveries[acked].acked {
		acked++
	}
	delivered, deliveredOK := pairField(info, "delivered")
	floor, floorOK := pairField(info, "ack_floor")
	ackPending, ackPendingOK := countField(info, "num_ack_pending")
	pending, pendingOK := countField(info, "num_pending")
	redelivered, redeliveredOK := countField(info, "num_redelivered")
	if !deliveredOK || !floorOK || !ackPendingOK || !pendingOK || !redeliveredOK || redelivered != 0 {
		return false
	}
	position := func(n int) sequencePair {
		if n == 0 {
			return sequencePair{}
		}
		return sequencePair{consumer: deliveries[n-1].consumer, stream: deliveries[n-1].stream, active: true}
	}
	for j := 0; j <= len(deliveries); j++ {
		for a := 0; a <= j && a <= acked; a++ {
			if delivered == position(j) && floor == position(a) && ackPending == uint64(j-a) && pending <= uint64(len(deliveries)-j) {
				return true
			}
		}
	}
	return false
}

// pairField is info's field as a position, false where it is missing or holds another shape.
func pairField(info map[string]any, field string) (sequencePair, bool) {
	object, _ := info[field].(map[string]any)
	if object == nil {
		return sequencePair{}, false
	}
	consumer, consumerOK := countField(object, "consumer_seq")
	stream, streamOK := countField(object, "stream_seq")
	_, active := object["last_active"]
	return sequencePair{consumer: consumer, stream: stream, active: active}, consumerOK && streamOK
}

// countField is info's field as a count, false where it is missing or no whole number.
func countField(info map[string]any, field string) (uint64, bool) {
	number, ok := info[field].(json.Number)
	if !ok {
		return 0, false
	}
	value, err := strconv.ParseUint(string(number), 10, 64)
	return value, err == nil
}
