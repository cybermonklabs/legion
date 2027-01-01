//go:build natslive

package logread

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestLiveReaderReadsALaneHeaderAgainAfterAFailedRead(t *testing.T) {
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
	if err != nil || !failed.Load() || got.Seq != 1 || !bytes.Contains(got.HeaderBlock, []byte("Test: stored\r\n")) {
		t.Fatalf("the lane message after a failed read of its header: %+v %v, read failed: %v", got, err, failed.Load())
	}
}

func TestLiveALaneMessageThatEndsBeforeItsHeaderIsReadIsAHole(t *testing.T) {
	rig := newOneServerRig(t)
	js := rig.js
	var reads atomic.Int32
	rig.takeRequests(t, func(target string, _ *nats.Msg) bool {
		if strings.HasPrefix(target, apiGet) && reads.Add(1) == 1 {
			body := []byte(`{"seq":1,"no_erase":true}`)
			if reply, err := rig.conn.Request("$JS.API.STREAM.MSG.DELETE.LOG", body, goesOnWithin); err != nil || !bytes.Contains(reply.Data, []byte(`"success":true`)) {
				t.Errorf("end the lane message: %v", err)
			}
		}
		return false
	})
	for _, subject := range []string{"notifications.envoy.brokerwake.session", "notifications.normal"} {
		if _, err := js.Publish(testwait.Context(t), subject, []byte("body")); err != nil {
			t.Fatal(err)
		}
	}
	r := openReader(t, rig, 1)
	for range 2 {
		got := nextUnderALongDeadline(t, r)
		var hole *Hole
		if !errors.As(got.err, &hole) || hole.First != 1 || hole.Last != 1 {
			t.Fatalf("the lane message that ended: %+v, want a hole of its number", got)
		}
	}
	after := openReader(t, rig, 2)
	if got := nextUnderALongDeadline(t, after); got.err != nil || got.seq != 2 {
		t.Fatalf("the message after the hole: %+v", got)
	}
}

func TestLiveALaneMessageThatChangesBeforeItsHeaderIsReadIsReadAgain(t *testing.T) {
	for _, changed := range []string{"subject", "time", "body"} {
		t.Run(changed, func(t *testing.T) {
			rig := newOneServerRig(t)
			js := rig.js
			var reads atomic.Int32
			rig.takeRequests(t, func(target string, req *nats.Msg) bool {
				if !strings.HasPrefix(target, apiGet) || reads.Add(1) != 1 {
					return false
				}
				reply, err := rig.conn.Request(target, req.Data, goesOnWithin)
				if err != nil {
					t.Error(err)
					return true
				}
				var answer struct {
					Message map[string]any `json:"message"`
				}
				if err := json.Unmarshal(reply.Data, &answer); err != nil {
					t.Error(err)
				}
				switch changed {
				case "subject":
					answer.Message["subject"] = "notifications.envoy.brokerwake.another"
				case "time":
					answer.Message["time"] = "2020-01-01T00:00:00Z"
				case "body":
					answer.Message["data"] = []byte("another body")
				}
				body, err := json.Marshal(answer)
				if err != nil {
					t.Error(err)
				}
				_ = req.Respond(body)
				return true
			})
			if _, err := js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: "notifications.envoy.brokerwake.session", Header: nats.Header{"Test": {"stored"}}, Data: []byte("body")}); err != nil {
				t.Fatal(err)
			}
			notes := map[unanswered.Kind]int{}
			r := openReader(t, rig, 1, WithNotes(func(n unanswered.Note) { notes[n.Kind]++ }))
			ctx := testwait.Context(t)
			got, err := r.Next(ctx)
			if err != nil || got.Seq != 1 || string(got.Data) != "body" || !bytes.Contains(got.HeaderBlock, []byte("Test: stored\r\n")) {
				t.Fatalf("the lane message whose %s changed between two reads: %+v, %v", changed, got, err)
			}
			if reads.Load() != 2 || notes[unanswered.Unknown] != 1 || notes[unanswered.Restarted] != 1 {
				t.Fatalf("%d header reads and the notes %v, want a second read after a new start that is noted once", reads.Load(), notes)
			}
		})
	}
}
