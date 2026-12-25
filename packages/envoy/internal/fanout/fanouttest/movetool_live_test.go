//go:build natslive

package fanouttest_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The move tool stand-in sends retire on envoy.fanout.v1.moveback from a connection the rig's auth
// callout admitted into CLIENTS as the operator entry of BROKER_NATS_SERVICES: fan-out, here the
// test as fan-out's storage user, reads in the request's one header, the Nats-Request-Info
// nats-server shares across CLIENTS' import, the CLIENTS account, a name tag under operator/, the
// same user, as the server names a callout's user by its answer's name, and no service account.
// The tool sends retire again while fan-out answers not_done, and stops at done. A client the
// callout admits under another entry's name crosses under that name, and the callout admits no
// user but the services' one.
func TestTheMoveToolStandInSendsAsTheOperatorEntry(t *testing.T) {
	t.Parallel()
	const sid, runID = "ses_move_back", "run-1"
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	conn, _ := rig.ConnectFanout(t, 1)
	requests := make(chan *natsgo.Msg, 8)
	sub, err := conn.ChanQueueSubscribe(listenerwire.MoveBackSubject, listenerwire.MoveBackQueue, requests)
	if err != nil {
		t.Fatalf("subscribe to %s in %s as fan-out's storage user: %v", listenerwire.MoveBackSubject, listenerwire.MoveBackQueue, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush fan-out's subscription: %v", err)
	}
	rig.AwaitAccountInterest(t, nativeaccounts.FanoutAccount, listenerwire.MoveBackSubject)

	tool := rig.MoveTool(t, 0)
	type retired struct {
		replies []native.MoveBackReply
		err     error
	}
	sent := make(chan retired, 1)
	go func() {
		replies, err := tool.Retire(testnats.Context(t), sid, runID)
		sent <- retired{replies, err}
	}()
	answers := []string{native.MoveBackRetireNotDone, native.MoveBackRetireDone}
	for _, answer := range answers {
		var request *natsgo.Msg
		select {
		case request = <-requests:
		case <-testnats.Context(t).Done():
			t.Fatalf("fan-out read no retire from the move tool")
		}
		info := requestInfo(t, request)
		if info.Account != nativeaccounts.ClientsAccount || info.NameTag != fanouttest.MoveToolEntry ||
			!strings.HasPrefix(info.NameTag, "operator/") || info.User != info.NameTag || info.Service != "" {
			t.Fatalf("the retire crossed as %+v; want account %s, the name tag %s under operator/, the same user and no service account",
				info, nativeaccounts.ClientsAccount, fanouttest.MoveToolEntry)
		}
		got, err := native.DecodeMoveBackRequest(request.Data)
		if err != nil || got != (native.MoveBackRequest{Session: sid, RunID: runID}) {
			t.Fatalf("the retire's body %s decodes to %+v, %v; want retire of %s in run %s", request.Data, got, err, sid, runID)
		}
		reply, err := native.EncodeMoveBackReply(native.MoveBackReply{Retire: answer})
		if err != nil {
			t.Fatalf("encode fan-out's answer: %v", err)
		}
		if err := request.Respond(reply); err != nil {
			t.Fatalf("answer the retire as fan-out's storage user: %v", err)
		}
	}
	var got retired
	select {
	case got = <-sent:
	case <-testnats.Context(t).Done():
		t.Fatalf("the move tool did not stop at fan-out's done")
	}
	if want := []native.MoveBackReply{{Retire: native.MoveBackRetireNotDone}, {Retire: native.MoveBackRetireDone}}; got.err != nil || !slices.Equal(got.replies, want) {
		t.Fatalf("the move tool read %+v, %v; want %+v", got.replies, got.err, want)
	}

	const other = "dispatch/forged"
	forger := rig.ConnectClients(t, 2, other)
	if err := forger.PublishRequest(listenerwire.MoveBackSubject, forger.NewRespInbox(), []byte("{}")); err != nil {
		t.Fatalf("send a request as %s: %v", other, err)
	}
	if err := forger.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the request as %s: %v", other, err)
	}
	select {
	case request := <-requests:
		if info := requestInfo(t, request); info.NameTag != other || info.User != other || info.Account != nativeaccounts.ClientsAccount {
			t.Fatalf("a request of the entry %s crossed as %+v", other, info)
		}
	case <-testnats.Context(t).Done():
		t.Fatalf("fan-out read no request of the entry %s", other)
	}

	if refused, err := natsgo.Connect(rig.Servers[0].URL(), natsgo.UserInfo("not-"+fanouttest.ClientsUser, fanouttest.MoveToolEntry), natsgo.NoReconnect()); !errors.Is(err, natsgo.ErrAuthorization) {
		if refused != nil {
			refused.Close()
		}
		t.Fatalf("a connection as another user than %s through the callout answered %v, want its refusal", fanouttest.ClientsUser, err)
	}
}

// moveBackSender is what a move-back request's Nats-Request-Info names of its sender.
type moveBackSender struct {
	Account string `json:"acc"`
	Service string `json:"svc"`
	User    string `json:"user"`
	NameTag string `json:"name_tag"`
}

// requestInfo is the sender request's one header names, failing the test where request carries any
// other header than the Nats-Request-Info nats-server shares across the import, or more than one.
func requestInfo(t *testing.T, request *natsgo.Msg) moveBackSender {
	t.Helper()
	if keys := slices.Sorted(maps.Keys(request.Header)); !slices.Equal(keys, []string{"Nats-Request-Info"}) || len(request.Header["Nats-Request-Info"]) != 1 {
		t.Fatalf("the request carries the headers %v, want the server's Nats-Request-Info alone", request.Header)
	}
	var info moveBackSender
	if err := json.Unmarshal([]byte(request.Header.Get("Nats-Request-Info")), &info); err != nil {
		t.Fatalf("decode the request's Nats-Request-Info %q: %v", request.Header.Get("Nats-Request-Info"), err)
	}
	return info
}
