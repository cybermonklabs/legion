//go:build storeaudit

package siterecord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readFromRequestSent(ctx context.Context, js nats.JetStreamContext, objects nats.ObjectStore) error {
	if _, err := js.StreamInfo("inner", nats.Context(ctx)); !errors.Is(err, nats.ErrStreamNotFound) {
		return fmt.Errorf("nested stream read returned %v, want not found", err)
	}
	got, err := objects.GetBytes("link", nats.Context(ctx))
	if err != nil {
		return err
	}
	if len(got) != 0 {
		return fmt.Errorf("linked object read returned %q, want empty", got)
	}
	return nil
}

func TestARequestSentObserverKeepsItsNestedCaller(t *testing.T) {
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	plain, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := plain.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: "nested", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	target, err := bucket.PutBytes("target", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.AddLink("link", target); err != nil {
		t.Fatal(err)
	}

	ctx := testwait.Context(t)
	var js nats.JetStreamContext
	var objects nats.ObjectStore
	var nestedErr error
	var sent, answered []string
	js = tracedContext(t, conn, nats.ClientTrace{
		RequestSent: func(subject string, _ []byte) {
			sent = append(sent, subject)
			if subject == "$JS.API.STREAM.INFO.outer" {
				nestedErr = readFromRequestSent(ctx, js, objects)
			}
		},
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) {
			answered = append(answered, subject)
		},
	})
	objects, err = js.ObjectStore("nested")
	if err != nil {
		t.Fatal(err)
	}
	sent, answered = nil, nil
	path := recorderFile(t)
	caller := Spawn()
	done := make(chan error, 1)
	go func() {
		defer caller.Adopt()()
		_, err := js.StreamInfo("outer", nats.Context(ctx))
		done <- err
	}()
	if err := testwait.Receive(t, "the outer read and its nested observer", done); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("outer stream read returned %v, want not found", err)
	}
	if nestedErr != nil {
		t.Fatal(nestedErr)
	}

	wantSent := []string{"$JS.API.STREAM.INFO.outer", "$JS.API.STREAM.INFO.inner", "$JS.API.STREAM.MSG.GET.OBJ_nested", "$JS.API.STREAM.MSG.GET.OBJ_nested"}
	wantAnswered := []string{"$JS.API.STREAM.INFO.inner", "$JS.API.STREAM.MSG.GET.OBJ_nested", "$JS.API.STREAM.MSG.GET.OBJ_nested", "$JS.API.STREAM.INFO.outer"}
	if !slices.Equal(sent, wantSent) || !slices.Equal(answered, wantAnswered) {
		t.Fatalf("caller trace sent %v and answered %v, want %v and %v", sent, answered, wantSent, wantAnswered)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != len(wantSent) || len(ends) != len(wantSent) {
		t.Fatalf("candidates %+v ended %v, want four confirmed requests", candidates, ends)
	}
	for i, r := range candidates {
		if r.Subject != wantSent[i] || ends[r.ID] != "confirmed" || r.LocalAddr != conn.LocalAddr() || r.RemoteAddr == "" {
			t.Errorf("request %d: %+v ended %q, want %s confirmed on %s", i, r, ends[r.ID], wantSent[i], conn.LocalAddr())
		}
		if i > 0 && !framesHold(r, "readFromRequestSent") {
			t.Errorf("nested request %s lost its own caller: %+v", r.Subject, r.Frames)
		}
		adopted, depth := 0, 0
		for _, f := range r.Frames {
			if strings.HasSuffix(f.Function, ".TestARequestSentObserverKeepsItsNestedCaller") {
				adopted++
			}
			if strings.HasSuffix(f.Function, ".(*obs).Get") {
				depth++
			}
		}
		if adopted != 1 {
			t.Errorf("request %s holds %d adopted outer callers, want one: %+v", r.Subject, adopted, r.Frames)
		}
		if i >= 2 && depth != i-1 {
			t.Errorf("object request %d holds %d native Get frames, want %d: %+v", i-2, depth, i-1, r.Frames)
		}
	}
}

func TestACompletedNestedObserverRestoresThePendingOuterRequest(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.StartConfig(t, `authorization { users: [
		{ user: "reader", password: "reader", permissions: { publish: { allow: ">", deny: "$JS.API.STREAM.INFO.outer" }, subscribe: ">" } }
	] }`, []string{"-js"}, false)
	refused := make(chan struct{}, 1)
	conn, _ := tracedConnection(t, uri, asUser(uri, "reader"), nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
		if sub == nil && errors.Is(err, nats.ErrPermissionViolation) {
			refused <- struct{}{}
		}
	}))
	ctx := testwait.Context(t)
	nested := make(chan error, 1)
	var js nats.JetStreamContext
	js = tracedContext(t, conn, nats.ClientTrace{RequestSent: func(subject string, _ []byte) {
		if subject == "$JS.API.STREAM.INFO.outer" {
			_, err := js.StreamInfo("inner", nats.Context(ctx))
			nested <- err
		}
	}})
	returned := make(chan error, 1)
	go func() {
		_, err := js.StreamInfo("outer", nats.Context(ctx))
		returned <- err
	}()
	if err := testwait.Receive(t, "the completed nested request", nested); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("nested request returned %v, want not found", err)
	}
	testwait.Receive(t, "the outer publication's refusal", refused)
	testwait.Until(t, "the outer request to queue its own native publication", func() (int, bool) {
		count := len(eligibleCandidates(connectionFor(conn), connectionFor(conn).source().Socket))
		return count, count == 1
	})
	Closing(conn)
	conn.Close()
	if err := testwait.Receive(t, "the outer request to return", returned); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("outer request returned %v, want connection closed", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || len(ends) != 2 {
		t.Fatalf("candidates %+v ended %v, want two confirmed requests", candidates, ends)
	}
	for _, candidate := range candidates {
		if ends[candidate.ID] != "confirmed" {
			t.Errorf("%s ended %q after its nested request completed, want confirmed", candidate.Subject, ends[candidate.ID])
		}
	}
}
