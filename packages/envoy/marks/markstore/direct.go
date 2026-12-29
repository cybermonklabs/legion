package markstore

import (
	"context"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/marks"
)

// directGet reads the newest value of key by a direct get, which an owner may ask for its own keys alone. Any
// server that holds the store can answer it, also with an older value, and it answers with nothing for one that it
// cannot read. So that never proves that the key holds nothing.
func directGet(ctx context.Context, conn *nats.Conn, bucket, key string) (marks.Found, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	answer, err := conn.RequestWithContext(ctx, "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key, nil)
	if err != nil {
		return marks.Found{}, err
	}
	switch status := answer.Header.Get("Status"); status {
	case "":
	case "404":
		return marks.Found{}, nil
	default:
		return marks.Found{}, fmt.Errorf("the answer is %s %s", status, answer.Header.Get("Description"))
	}
	revision, err := strconv.ParseUint(answer.Header.Get(jetstream.SequenceHeader), 10, 64)
	if err != nil {
		return marks.Found{}, fmt.Errorf("the answer names no sequence: %w", err)
	}
	return found(revision, answer.Header, answer.Data), nil
}

// found is the value of a stored message. One that deletes or purges its key holds none.
func found(revision uint64, header nats.Header, data []byte) marks.Found {
	if operation := header.Get("KV-Operation"); operation == "DEL" || operation == "PURGE" {
		return marks.Found{Revision: revision}
	}
	return marks.Found{Revision: revision, Data: append([]byte{}, data...), Expires: header.Get(jetstream.MsgTTLHeader) != ""}
}
