//go:build unix

package wirerecord

import (
	"encoding/json"
	"strconv"
	"strings"
)

// startupStateToken stands for a durable's delivery state in a startup consumer read that equals
// one whole state the durable passes through in the same program's startup traffic.
const startupStateToken = "<startup-state>"

// startupStateFields are the only fields of a consumer's info that a startup read may show at any
// such state; delivered holds delivered.last_active.
var startupStateFields = []string{"delivered", "ack_floor", "num_ack_pending", "num_pending", "num_redelivered"}

// startupConsumerStates replaces, in each CONSUMER.LIST or CONSUMER.INFO answer a program received
// during startup, the delivery state of a durable that program consumed during startup with
// startupStateToken, where that state is one whole state the program's startup deliveries and +ACKs
// to the durable pass through. A program can read its durable while its own startup publications
// are stored and delivered to it, so the read lands at any of those states. Every other field, and
// every read outside startup, stays as recorded.
func startupConsumerStates(capture Capture) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		deliveries := startupDeliveries(operations)
		if len(deliveries) == 0 {
			programs[program] = operations
			continue
		}
		rewritten := make([]Operation, len(operations))
		for i, operation := range operations {
			if operation.Step == "startup" && operation.Direction == "server" && operation.PayloadBase64 == "" {
				operation.Payload = rewriteStartupStates(operation.Payload, deliveries)
			}
			rewritten[i] = operation
		}
		programs[program] = rewritten
	}
	capture.Programs = programs
	return capture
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
// isStartupState holds, or payload unchanged where it is no consumer read or nothing matches.
func rewriteStartupStates(payload string, deliveries map[string][]startupDelivery) string {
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
		}
	case "io.nats.jetstream.api.v1.consumer_info_response":
		changed = replaceStartupState(answer, deliveries)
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
