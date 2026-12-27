//go:build storeaudit

package siterecord

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/siterecord/internal/promotedfixture"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func promotedTestRequest(t *testing.T, ctx context.Context, holder promotedfixture.Holder, subject string) {
	t.Helper()
	defer NativePromotedPublication(holder, []int{0}, subject, "RequestWithContext")()
	if _, err := holder.RequestWithContext(ctx, subject, nil); err != nil {
		t.Fatal(err)
	}
}

type requester interface {
	RequestWithContext(context.Context, string, []byte) (*nats.Msg, error)
}

type publisher interface{ PublishMsg(*nats.Msg) error }

type requesterHolder struct{ requester }

type publisherHolder struct{ publisher }

type hiddenConnection = nats.Conn

type label struct{ text string }

type genericHolder[T any] struct {
	note T
	*hiddenConnection
}

type connectionCarrier struct{ *hiddenConnection }

type ownRequester struct{ *hiddenConnection }

func (own ownRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	defer Enter("own-requester")()
	defer NativePublication(own.hiddenConnection, subject, "RequestWithContext")()
	return own.hiddenConnection.RequestWithContext(ctx, subject, data)
}

func registerPromotion(t *testing.T, witness any, method string, fieldPath ...int) {
	t.Helper()
	if !RegisterNativePromotion(witness, method, fieldPath) {
		t.Fatalf("the promotion of %s that %T proves at %v was refused", method, witness, fieldPath)
	}
}

func dispatchedTestRequest(t *testing.T, ctx context.Context, held requester, subject string) {
	t.Helper()
	defer NativePromotedPublication(CaptureDispatchedReceiver(held, nil, "RequestWithContext"), nil, subject, "RequestWithContext")()
	if _, err := held.RequestWithContext(ctx, subject, nil); err != nil {
		t.Fatal(err)
	}
}

func dispatchedHolderRequest(t *testing.T, ctx context.Context, holder promotedfixture.Holder, subject string) {
	t.Helper()
	registerPromotion(t, (*promotedfixture.Holder)(nil), "RequestWithContext", 0)
	dispatchedTestRequest(t, ctx, holder, subject)
}

func promotingLocalHolder(t *testing.T, conn *nats.Conn) requester {
	t.Helper()
	type holder struct{ connectionCarrier }
	registerPromotion(t, (*holder)(nil), "RequestWithContext", 0, 0)
	return holder{connectionCarrier{conn}}
}

func owningLocalHolder(conn *nats.Conn) requester {
	type holder struct{ ownRequester }
	return holder{ownRequester{conn}}
}

func capturedPromotedPublisher(holder *promotedfixture.Holder) (func(*nats.Msg) error, any) {
	target := holder.PublishMsg
	receiver := CapturePromotedReceiver(holder, []int{0})
	return func(message *nats.Msg) error {
		defer NativePromotedPublication(receiver, nil, message.Subject, "PublishMsg")()
		return target(message)
	}, receiver
}

func TestPromotedNativePublicationKeepsInnermostRawOwnership(t *testing.T) {
	for _, row := range []struct {
		name        string
		otherConn   bool
		inner       string
		actual      string
		wantRefusal string
		request     func(*testing.T, context.Context, promotedfixture.Holder, string)
	}{
		{name: "matching hidden receiver", inner: "same", actual: "same", request: promotedTestRequest},
		{name: "wrong connection", otherConn: true, inner: "same", actual: "same", wantRefusal: "connection_mismatch", request: promotedTestRequest},
		{name: "inner subject mismatch cannot use outer", inner: "inner", actual: "same", wantRefusal: "subject_mismatch", request: promotedTestRequest},
		{name: "matching dispatched receiver", inner: "same", actual: "same", request: dispatchedHolderRequest},
		{name: "wrong dispatched connection", otherConn: true, inner: "same", actual: "same", wantRefusal: "connection_mismatch", request: dispatchedHolderRequest},
		{name: "dispatched inner subject mismatch cannot use outer", inner: "inner", actual: "same", wantRefusal: "subject_mismatch", request: dispatchedHolderRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			other, _ := tracedConnection(t, uri)
			selected := conn
			if row.otherConn {
				selected = other
			}
			holder := promotedfixture.New(selected)
			if reflect.ValueOf(holder).Field(0).CanInterface() {
				t.Fatal("fixture does not hide its promoted native pointer")
			}
			path := recorderFile(t)
			ctx := testwait.Context(t)
			defer Enter("promoted-outer")()
			outer := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
			var inner Request
			func() {
				defer Enter("promoted-inner")()
				inner = Raw(ctx, conn, "$JS.API.STREAM.INFO."+row.inner)
				row.request(t, ctx, holder, "$JS.API.STREAM.INFO."+row.actual)
				inner.Answered()
				inner.Returned(nil)
			}()
			nativeTestRequest(t, ctx, conn, "$JS.API.STREAM.INFO.same")
			outer.Answered()
			outer.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			in, out := proofs[inner.candidate.id], proofs[outer.candidate.id]
			wantInner := "confirmed"
			if row.wantRefusal != "" {
				wantInner = "dropped"
			}
			if in == nil || in.Publication == nil || in.Publication.Refusal != row.wantRefusal || in.Publication.Matched != (row.wantRefusal == "") || ends[inner.candidate.id] != wantInner {
				t.Fatalf("hidden native receiver ownership: %+v, ends %v, want inner %s", in, ends, wantInner)
			}
			if out == nil || out.Publication == nil || !out.Publication.Matched || ends[outer.candidate.id] != "confirmed" || out.Publication.ID == in.Publication.ID {
				t.Fatalf("inner publication consumed outer attempt: outer %+v, inner %+v, ends %v", out, in, ends)
			}
			if row.wantRefusal == "" && in.Publication.Connection != in.Connection {
				t.Fatalf("matched receiver did not retain validated connection identity: %+v", in)
			}
		})
	}
}

func TestPromotedNativePublicationKeepsSavedReceiverAndArgumentOrder(t *testing.T) {
	for _, mode := range []string{"saved method", "saved method argument mutation"} {
		t.Run(mode, func(t *testing.T) {
			bindRecorderTest(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			other, _ := tracedConnection(t, uri)
			holder := promotedfixture.New(conn)
			publish, receiver := capturedPromotedPublisher(&holder)
			if mode == "saved method" {
				holder = promotedfixture.New(other)
			}
			path := recorderFile(t)
			ctx := testwait.Context(t)
			defer Enter("saved-promoted-receiver")()
			raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.saved")
			inbox := conn.NewInbox()
			replies, err := conn.SubscribeSync(inbox)
			if err != nil {
				t.Fatal(err)
			}
			defer replies.Unsubscribe()
			message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.saved", Reply: inbox}
			if mode == "saved method argument mutation" {
				err = func() error {
					direct, snapshot := capturedPromotedPublisher(&holder)
					receiver = snapshot
					return direct(func() *nats.Msg {
						holder = promotedfixture.New(other)
						runtime.GC()
						return message
					}())
				}()
			} else {
				err = publish(message)
			}
			if err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			snapshot := receiver.(promotedReceiver)
			if snapshot.pointer != reflect.ValueOf(conn).Pointer() || snapshot.held.Pointer() != reflect.ValueOf(conn).Pointer() {
				t.Fatal("captured endpoint changed after its hidden field was replaced and GC ran")
			}
			if _, err := replies.NextMsgWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			raw.Answered()
			raw.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			proof := proofs[raw.candidate.id]
			if proof == nil || proof.Publication == nil || !proof.Publication.Matched || proof.Publication.Connection != proof.Connection || ends[raw.candidate.id] != "confirmed" {
				t.Fatalf("saved receiver was rebound by holder mutation: %+v, ends %v", proof, ends)
			}
			if reflect.ValueOf(holder).Field(0).Pointer() != reflect.ValueOf(other).Pointer() {
				t.Fatal("holder mutation did not actually replace the native connection")
			}
		})
	}
}

func TestPromotedNativePublicationRefusesAmbiguousActivation(t *testing.T) {
	bindRecorderTest(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	path := recorderFile(t)
	ctx := testwait.Context(t)
	defer Enter("ambiguous-promoted")()
	first := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	second := Raw(ctx, conn, "$JS.API.STREAM.INFO.same")
	promotedTestRequest(t, ctx, promotedfixture.New(conn), "$JS.API.STREAM.INFO.same")
	second.Answered()
	second.Returned(nil)
	first.Answered()
	first.Returned(nil)
	proofs, ends := latestEvidence(t, path)
	for _, request := range []Request{first, second} {
		proof := proofs[request.candidate.id]
		if proof == nil || proof.Publication == nil || proof.Publication.Matched || proof.Publication.Refusal != "ambiguous_raw_activation" || ends[request.candidate.id] != "dropped" {
			t.Fatalf("promoted publication bypassed activation ambiguity: %+v, ends %v", proof, ends)
		}
	}
}

func TestPromotedReceiverInspectionPreservesNativeNilBehavior(t *testing.T) {
	bindRecorderTest(t)
	recorderFile(t)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.nil"}
	holder := promotedfixture.New(nil)
	var got error
	func() {
		defer NativePromotedPublication(holder, []int{0}, message.Subject, "PublishMsg")()
		got = holder.PublishMsg(message)
	}()
	if got != nats.ErrInvalidConnection {
		t.Fatalf("nil concrete native receiver returned %v, want %v", got, nats.ErrInvalidConnection)
	}
	var pointer *promotedfixture.Holder
	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		defer NativePromotedPublication(pointer, []int{0}, message.Subject, "PublishMsg")()
		_ = pointer.PublishMsg(message)
	}()
	if !panicked {
		t.Fatal("inspection suppressed the original nil outer dereference panic")
	}
}

func TestDispatchedPublicationFollowsItsDynamicHolder(t *testing.T) {
	for _, row := range []struct {
		name  string
		hold  func(*testing.T, *nats.Conn) requester
		entry string
	}{
		{"native connection", func(_ *testing.T, conn *nats.Conn) requester { return conn }, "dispatch"},
		{"named holder", func(t *testing.T, conn *nats.Conn) requester {
			registerPromotion(t, (*promotedfixture.Holder)(nil), "RequestWithContext", 0)
			return promotedfixture.New(conn)
		}, "dispatch"},
		{"pointer to a named holder", func(t *testing.T, conn *nats.Conn) requester {
			registerPromotion(t, (**promotedfixture.Holder)(nil), "RequestWithContext", 0)
			holder := promotedfixture.New(conn)
			return &holder
		}, "dispatch"},
		{"unnamed holder with several embedded fields", func(t *testing.T, conn *nats.Conn) requester {
			holder := struct {
				label
				*hiddenConnection
			}{label{"first"}, conn}
			registerPromotion(t, &holder, "RequestWithContext", 1)
			return holder
		}, "dispatch"},
		{"generic holder", func(t *testing.T, conn *nats.Conn) requester {
			registerPromotion(t, (*genericHolder[string])(nil), "RequestWithContext", 1)
			return genericHolder[string]{"note", conn}
		}, "dispatch"},
		{"generic holder known by its reflected type", func(t *testing.T, conn *nats.Conn) requester {
			outer := reflect.TypeFor[struct{ Held []genericHolder[int] }]()
			registerPromotion(t, outer.Field(0).Type.Elem(), "RequestWithContext", 1)
			return genericHolder[int]{1, conn}
		}, "dispatch"},
		{"holder of another interface", func(t *testing.T, conn *nats.Conn) requester {
			registerPromotion(t, (*requesterHolder)(nil), "RequestWithContext", 0)
			registerPromotion(t, (*promotedfixture.Holder)(nil), "RequestWithContext", 0)
			return requesterHolder{promotedfixture.New(conn)}
		}, "dispatch"},
		{"local holder", promotingLocalHolder, "dispatch"},
		{"own method", func(_ *testing.T, conn *nats.Conn) requester { return ownRequester{conn} }, "own-requester"},
		{"own method behind another interface", func(t *testing.T, conn *nats.Conn) requester {
			registerPromotion(t, (*requesterHolder)(nil), "RequestWithContext", 0)
			return requesterHolder{ownRequester{conn}}
		}, "own-requester"},
		{"own method in a local holder of the same name", func(t *testing.T, conn *nats.Conn) requester {
			promoting, owning := promotingLocalHolder(t, conn), owningLocalHolder(conn)
			first, second := reflect.TypeOf(promoting), reflect.TypeOf(owning)
			if first == second || first.PkgPath() != second.PkgPath() || first.Name() != second.Name() {
				t.Fatalf("the local holders are %v and %v, want two types of one name", first, second)
			}
			return owning
		}, "own-requester"},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			held := row.hold(t, conn)
			path := recorderFile(t)
			ctx := testwait.Context(t)
			defer Enter("dispatch")()
			raw := Raw(ctx, conn, "$JS.API.STREAM.INFO.dispatched")
			dispatchedTestRequest(t, ctx, held, "$JS.API.STREAM.INFO.dispatched")
			raw.Answered()
			raw.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			proof := proofs[raw.candidate.id]
			if proof == nil || !proof.Valid || proof.Publication == nil || !proof.Publication.Matched || proof.Publication.Connection != proof.Connection || ends[raw.candidate.id] != "confirmed" {
				t.Fatalf("dispatched publication: %+v, ends %v", proof, ends)
			}
			entry := ""
			for _, app := range proof.Applications {
				if app.ID == proof.Publication.Application {
					entry = app.Entry
				}
			}
			if entry != row.entry {
				t.Fatalf("the publication came from %q, want %q: %+v", entry, row.entry, proof)
			}
		})
	}
}

func TestDispatchedPublicationWithoutAConnectionLeavesItsAttempt(t *testing.T) {
	for _, row := range []struct {
		name   string
		held   requester
		panics bool
		want   error
	}{
		{name: "nil interface", panics: true},
		{name: "nil holder", held: (*promotedfixture.Holder)(nil), panics: true},
		{name: "nil connection", held: (*nats.Conn)(nil), want: nats.ErrInvalidConnection},
		{name: "nil connection in a holder", held: promotedfixture.New(nil), want: nats.ErrInvalidConnection},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			registerPromotion(t, (*promotedfixture.Holder)(nil), "RequestWithContext", 0)
			registerPromotion(t, (**promotedfixture.Holder)(nil), "RequestWithContext", 0)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			path := recorderFile(t)
			ctx := testwait.Context(t)
			const subject = "$JS.API.STREAM.INFO.later"
			defer Enter("dispatch")()
			raw := Raw(ctx, conn, subject)
			panicked, err := func() (panicked bool, err error) {
				defer func() { panicked = recover() != nil }()
				defer NativePromotedPublication(CaptureDispatchedReceiver(row.held, nil, "RequestWithContext"), nil, subject, "RequestWithContext")()
				_, err = row.held.RequestWithContext(ctx, subject, nil)
				return false, err
			}()
			if panicked != row.panics || !errors.Is(err, row.want) {
				t.Fatalf("the call panicked %v and returned %v, want %v and %v", panicked, err, row.panics, row.want)
			}
			nativeTestRequest(t, ctx, conn, subject)
			raw.Answered()
			raw.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			proof := proofs[raw.candidate.id]
			if proof == nil || proof.Publication == nil || !proof.Publication.Matched || ends[raw.candidate.id] != "confirmed" {
				t.Fatalf("a call that sent nothing took the attempt: %+v, ends %v", proof, ends)
			}
		})
	}
}

func TestDispatchedPublicationKeepsTheReceiverGoInvokes(t *testing.T) {
	for _, row := range []struct {
		name string
		save func(first, second *nats.Conn) (publish func(*nats.Msg) error, receiver any, invoked *nats.Conn)
	}{
		{"connection of a held pointer replaced", func(first, second *nats.Conn) (func(*nats.Msg) error, any, *nats.Conn) {
			holder := promotedfixture.New(first)
			var held publisher = &holder
			publish, receiver := held.PublishMsg, CaptureDispatchedReceiver(held, nil, "PublishMsg")
			holder = promotedfixture.New(second)
			return publish, receiver, second
		}},
		{"embedded interface replaced", func(first, second *nats.Conn) (func(*nats.Msg) error, any, *nats.Conn) {
			outer := publisherHolder{promotedfixture.New(first)}
			publish, receiver := outer.PublishMsg, CaptureDispatchedReceiver(&outer, []int{0}, "PublishMsg")
			outer.publisher = promotedfixture.New(second)
			return publish, receiver, first
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			registerPromotion(t, (*promotedfixture.Holder)(nil), "PublishMsg", 0)
			registerPromotion(t, (**promotedfixture.Holder)(nil), "PublishMsg", 0)
			_, uri := testnats.Start(t)
			first, _ := tracedConnection(t, uri)
			second, _ := tracedConnection(t, uri)
			publish, receiver, invoked := row.save(first, second)
			path := recorderFile(t)
			ctx := testwait.Context(t)
			defer Enter("saved-dispatch")()
			raw := Raw(ctx, invoked, "$JS.API.STREAM.INFO.saved")
			inbox := invoked.NewInbox()
			replies, err := invoked.SubscribeSync(inbox)
			if err != nil {
				t.Fatal(err)
			}
			defer replies.Unsubscribe()
			sent := invoked.Stats().OutMsgs
			message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.saved", Reply: inbox}
			err = func() error {
				defer NativePromotedPublication(receiver, nil, message.Subject, "PublishMsg")()
				return publish(message)
			}()
			if err != nil {
				t.Fatal(err)
			}
			if now := invoked.Stats().OutMsgs; now != sent+1 {
				t.Fatalf("the expected connection sent %d messages, want 1", now-sent)
			}
			if _, err := replies.NextMsgWithContext(ctx); err != nil {
				t.Fatal(err)
			}
			raw.Answered()
			raw.Returned(nil)
			proofs, ends := latestEvidence(t, path)
			proof := proofs[raw.candidate.id]
			if proof == nil || proof.Publication == nil || !proof.Publication.Matched || proof.Publication.Connection != proof.Connection || ends[raw.candidate.id] != "confirmed" {
				t.Fatalf("the proof does not follow the connection that sent the message: %+v, ends %v", proof, ends)
			}
		})
	}
}

func TestNativePromotionRefusesAnUnprovenPath(t *testing.T) {
	type holder struct {
		*hiddenConnection
		connectionCarrier
		Note label
	}
	for _, row := range []struct {
		name      string
		witness   any
		method    string
		fieldPath []int
	}{
		{"no witness", nil, "Publish", []int{0}},
		{"witness that is no pointer", holder{}, "Publish", []int{0}},
		{"method that publishes nothing", (*holder)(nil), "Close", []int{0}},
		{"no path", (*holder)(nil), "Publish", nil},
		{"field outside the holder", (*holder)(nil), "Publish", []int{3}},
		{"field that is not embedded", (*holder)(nil), "Publish", []int{2}},
		{"path that stops before a connection", (*holder)(nil), "Publish", []int{1}},
		{"second path for one method", (*holder)(nil), "Publish", []int{1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			bindRecorderTest(t)
			registerPromotion(t, (*holder)(nil), "Publish", 0)
			if _, valid := currentBinding(); !valid {
				t.Fatal("a proven promotion invalidated the binding")
			}
			if RegisterNativePromotion(row.witness, row.method, row.fieldPath) {
				t.Fatal("the unproven promotion was accepted")
			}
			if _, valid := currentBinding(); valid {
				t.Fatal("the refused promotion left the binding valid")
			}
		})
	}
}
