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

func found(revision uint64, header nats.Header, data []byte) marks.Found {
	if operation := header.Get("KV-Operation"); operation == "DEL" || operation == "PURGE" {
		return marks.Found{Revision: revision}
	}
	return marks.Found{Revision: revision, Data: append([]byte{}, data...), Expires: header.Get(jetstream.MsgTTLHeader) != ""}
}
