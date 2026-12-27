package rolestore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var errNobodyKnows = errors.New("nobody can say whether the project is public")

func public(ctx context.Context, stores roleservice.Stores, project string) error {
	if stores.Projects.Public(ctx, project) == rolelease.Unknown {
		return errNobodyKnows
	}
	return nil
}

// The server says "not found" for a record in a block that it cannot open. A role whose lease is read that
// way has a holder, and the same holds for each other record. The byte limit gives small blocks, so that
// four fillers close the one with the records.
func TestARecordThatCannotBeReadIsNotAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const broken = 2
	r := start(t)
	streams := []string{leasesStream, claimsStream, presenceStream, marksStream, projectsStream}
	for _, stream := range streams {
		small := rolestoretest.Configs()[stream]
		small.MaxBytes = 100_000
		rolestoretest.Delete(t, r.conn, stream)
		rolestoretest.Make(t, r.cluster, r.conn, small)
	}
	r.reconciled(t, 0)
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", []byte("held"))
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	r.seen(t, "ses_1", "p1")
	rolestoretest.Mark(t, r.conn, "ses_1", "actor-1", 1, nil)
	rolestoretest.Resume(t, r.conn, "ses_1", moved)
	r.put(t, bus.PrivateProjectsBucket, "ACME", []byte("private"))

	var blocks []string
	for _, stream := range streams {
		bucket := stream[len("KV_"):]
		for range 4 {
			r.put(t, bucket, "filler", make([]byte, 10_000))
		}
		if stream == projectsStream {
			r.put(t, bucket, bus.PrivateProjectsSyncedKey, nil)
		}
		blocks = append(blocks, filepath.Join(r.cluster.Servers[broken].StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "1.blk"))
	}
	stored := func() {
		for _, stream := range streams {
			info, err := r.js.StreamInfo(stream)
			if err != nil {
				t.Fatal(err)
			}
			r.cluster.AwaitStreamStored(t, "$G", stream, 3, info.State.LastSeq)
		}
	}
	chmod := func(mode os.FileMode) {
		for _, block := range blocks {
			if err := os.Chmod(block, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	stored()
	r.cluster.Servers[broken].Stop(t)
	chmod(0)
	r.cluster.Servers[broken].Start(t)
	r.cluster.AwaitReady(t)
	stored()
	for _, stream := range streams {
		r.cluster.MoveStreamLeader(t, stream, broken)
	}

	stores := r.open(t, r.client(t, r.cluster.URL()))
	reads := map[string]func(ctx context.Context) error{
		"the lease": func(ctx context.Context) error {
			record, err := stores.Leases.Read(ctx, "ACME.reviewer")
			if err == nil && string(record.Value) != "held" {
				t.Errorf("the lease is read as %+v", record)
			}
			return err
		},
		"the groups": func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"the presence": func(ctx context.Context) error {
			answer, err := stores.Presence.Read(ctx, "ses_1", "p1")
			if err == nil && answer.Seen.IsZero() {
				t.Errorf("the presence is read as %+v", answer)
			}
			return err
		},
		"the mark":           func(ctx context.Context) error { _, err := stores.Marks.Read(ctx, "ses_1"); return err },
		"the standing marks": func(ctx context.Context) error { _, err := stores.Marks.Standing(ctx); return err },
		"the project":        func(ctx context.Context) error { return public(ctx, stores, "ACME") },
	}
	for name, read := range reads {
		if err := read(testwait.Context(t)); !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, errNobodyKnows) {
			t.Errorf("%s in a block that does not open: %v", name, err)
		}
	}
	if record, err := stores.Leases.Read(testwait.Context(t), "nobody"); err != nil || record.Found {
		t.Errorf("a key that nobody wrote is read as %+v (%v), want none", record, err)
	}
	chmod(0o640)
	for name, read := range reads {
		if err := read(testwait.Context(t)); err != nil {
			t.Errorf("%s once its block opens again: %v", name, err)
		}
	}
}

// Without a leader nobody answers for the streams. A read asks again until somebody does, and a write is
// sent once.
func TestAStreamWithoutALeader(t *testing.T) {
	r := start(t)
	rolestoretest.Private(t, r.conn)
	var opened []roleservice.Stores
	for _, server := range r.cluster.Servers {
		opened = append(opened, r.open(t, r.client(t, server.URL())))
	}
	leaderless := testnats.HoldStreamWithoutLeader(t, r.cluster, leasesStream, 2*time.Second)
	stores := opened[leaderless.Kept]

	reads := map[string]func(ctx context.Context) error{
		"a lease":            func(ctx context.Context) error { _, err := stores.Leases.Read(ctx, "ACME.reviewer"); return err },
		"the keys":           func(ctx context.Context) error { _, err := stores.Links.Keys(ctx, ">"); return err },
		"the groups":         func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"a presence":         func(ctx context.Context) error { _, err := stores.Presence.Read(ctx, "ses_1", "p1"); return err },
		"the presences":      func(ctx context.Context) error { _, err := stores.Presence.Known(ctx); return err },
		"a mark":             func(ctx context.Context) error { _, err := stores.Marks.Read(ctx, "ses_1"); return err },
		"the standing marks": func(ctx context.Context) error { _, err := stores.Marks.Standing(ctx); return err },
		"a project":          func(ctx context.Context) error { return public(ctx, stores, "ACME") },
		"the copy":           func(ctx context.Context) error { _, err := stores.Held.All(ctx); return err },
	}
	writes := map[string]func(ctx context.Context) error{
		"a lease": func(ctx context.Context) error {
			record, err := stores.Leases.Read(ctx, "ACME.reviewer")
			if err != nil {
				return err
			}
			_, err = stores.Leases.Write(ctx, "ACME.reviewer", []byte("held"), record.Revision)
			return err
		},
		"a notice": func(ctx context.Context) error {
			return stores.Notices.Store(ctx, storetest.NoticeSubject, "notice.role.1", nil)
		},
	}
	started := time.Now()
	if landed, err := stores.Leases.Write(testwait.Context(t), "ACME.architect", nil, 0); err == nil {
		t.Errorf("without a leader a lease is written: %t", landed)
	}
	if err := writes["a notice"](testwait.Context(t)); err == nil {
		t.Error("without a leader a notice is stored")
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("without a leader two writes took %s", took)
	}

	ended := make(chan string, len(reads))
	for name, read := range reads {
		go func() {
			if err := read(testwait.Context(t)); errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s waits for one answer until its act ends: %v", name, err)
			}
			ended <- name
		}()
	}
	testwait.Span(t, 2*time.Second, "the streams have no leader for so long")
	leaderless.Restart(t)
	r.cluster.AwaitReady(t)
	for range reads {
		testwait.Receive(t, "a read that began without a leader to end", ended)
	}
	for _, calls := range []map[string]func(ctx context.Context) error{reads, writes} {
		for name, call := range calls {
			testwait.Until(t, name+" to work once there is a leader", func() (error, bool) {
				err := call(testwait.Context(t))
				return err, err == nil
			})
		}
	}
	testwait.Until(t, "the copy to have the lease that came last", func() (string, bool) {
		all, err := stores.Held.All(testwait.Context(t))
		if err != nil {
			return err.Error(), false
		}
		if string(all["ACME.reviewer"]) != "held" {
			t.Fatalf("the copy says that it is whole, and has %q", all)
		}
		return "", true
	})
	if _, err := stores.Marks.Read(testwait.Context(t), native.MarkRecordKeyPrefix); err == nil {
		t.Error("a session that cannot have a key is read without an error")
	}
}
