//go:build natslive && unix

package logread

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveReaderRetriesFailedLaneReadBeforeReturning(t *testing.T) {
	rig := newLiveRig(t)
	ctx := testwait.Context(t)
	if _, err := rig.js.PublishMsg(ctx, &nats.Msg{Subject: "notifications.envoy.brokerwake.session", Header: nats.Header{"Test": {"stored"}}, Data: []byte("body")}); err != nil {
		t.Fatal(err)
	}
	const prefix = "lane.test.API"
	var failed atomic.Bool
	sub, err := rig.conn.Subscribe(prefix+".>", func(req *nats.Msg) {
		target := "$JS.API" + strings.TrimPrefix(req.Subject, prefix)
		if strings.Contains(target, ".CONSUMER.MSG.NEXT.") {
			_ = rig.conn.PublishRequest(target, req.Reply, req.Data)
			return
		}
		if strings.Contains(target, ".STREAM.MSG.GET.") && failed.CompareAndSwap(false, true) {
			_ = req.Respond([]byte(`{"error":{"code":500,"err_code":10028,"description":"held read"}}`))
			return
		}
		reply, err := rig.conn.RequestWithContext(ctx, target, req.Data)
		if err == nil {
			_ = req.RespondMsg(reply)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.NewWithAPIPrefix(rig.conn, prefix)
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	r := openReader(t, rig, 1)
	got, err := r.Next(ctx)
	if err == nil || got.Seq != 0 || !failed.Load() {
		t.Fatalf("failed lane read returned a message: %+v %v", got, err)
	}
	got, err = r.Next(ctx)
	if err != nil || got.Seq != 1 || !bytes.Contains(got.HeaderBlock, []byte("Test: stored\r\n")) {
		t.Fatalf("retry lost the pending lane message: %+v %v", got, err)
	}
}
