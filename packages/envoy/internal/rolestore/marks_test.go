package rolestore_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/rolelease"
)

// endsWithoutATime takes the store's time out of the answers about one mark that ended. Nobody knows how long its agent
// has had to come back, and the other marks are read as ever.
func endsWithoutATime(t *testing.T, r *rig) {
	r.lose(t, marksStream)
	owner := rolestoretest.MarksOver(t, r.conn)
	owner.Complete(storetest.MarkOwner)
	const id = "0123456789abcdef0123456789abcdef"
	untimed, timed := rolelease.MarkName{Owner: storetest.MarkOwner, Session: "ses_1"}, rolelease.MarkName{Owner: storetest.MarkOwner, Session: "ses_2"}
	for _, name := range []rolelease.MarkName{untimed, timed} {
		owner.Suspend(name, id, time.Now())
		owner.End(name, time.Now())
	}
	taken := 0
	conn := testnats.Connect(t, testnats.StartRewritingAnswers(t, r.conn, func(_, answer []byte) []byte {
		var got map[string]any
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Errorf("decode %s: %v", answer, err)
			return answer
		}
		message, _ := got["message"].(map[string]any)
		if message["subject"] != "$KV."+native.MarksBucket+"."+markKey(t, untimed) {
			return answer
		}
		delete(message, "time")
		taken++
		answer, _ = json.Marshal(got)
		return answer
	}), nats.ReconnectBufSize(-1))
	store, err := markstore.New(conn, "rolestore", nil)
	if err != nil {
		t.Fatal(err)
	}
	read := rolestore.MarksIn(store, marks.Owners{storetest.MarkOwner: {}})
	ctx := testwait.Context(t)
	all, err := read.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[rolelease.MarkName]rolelease.Answer{untimed: rolelease.Unknown, timed: rolelease.No} {
		one, err := read.Read(ctx, name)
		if err != nil || one.Stands != want || all.Marks[name].Stands != want || one.Spoiled != (want == rolelease.Unknown) {
			t.Errorf("the mark of %s is read as %+v (%v) and listed as %+v, want one that stands: %v", name.Session, one, err, all.Marks[name], want)
		}
	}
	if taken != 2 {
		t.Errorf("the time was taken out of %d answers, want 2", taken)
	}
}
