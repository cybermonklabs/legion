//go:build natslive

package store_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A restore gives ENVOY_MAILBOXES a new identity after an install read a mailbox-fence version at
// the stream's leader and before it deletes that version. The restored stream holds the version at
// the same sequence, so a delete by sequence would reach a stream whose identity its holder never
// verified. The install reads ENVOY_MAILBOXES' identity at its leader before each such delete,
// finds another than the one its holder took at its activation, sends no delete and stops
// (store.ErrRestored): a contender's install of the mailbox fence over a crashed owner's leftover,
// before its store, and an owner's refresh, after its store, before it deletes the version it
// replaced.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAMailboxRestoredBeforeAFenceDeleteStopsTheInstallWithNoDelete(t *testing.T) {
	const p = 0
	subject := native.MailboxFenceSubject(p)
	for _, row := range []struct {
		name string
		// install makes the install the test holds at its identity read, and answers it and the
		// proxy of its connection.
		install func(t *testing.T, r *restoreRig) (func() error, *testnats.Proxy)
	}{
		{
			name: "a contender's install over a leftover",
			install: func(t *testing.T, r *restoreRig) (func() error, *testnats.Proxy) {
				r.acquire(t, 0, config(p, holderA))
				fanouttest.StoreLeftover(t, r.ops.Leader(native.MailboxStream), r.ops.JetStream(native.MailboxStream), native.MailboxStream, subject)
				b, _, proxy := r.contender(t, 1, config(p, holderB))
				takeKey(t, b)
				if err := b.InstallCopyFence(testnats.Context(t)); err != nil {
					t.Fatalf("B's copy fence: %v", err)
				}
				return func() error { return b.InstallMailboxFence(testnats.Context(t)) }, proxy
			},
		},
		{
			name: "an owner's refresh",
			install: func(t *testing.T, r *restoreRig) (func() error, *testnats.Proxy) {
				a, _, proxy := r.acquire(t, 0, config(p, holderA))
				return func() error {
					err := a.RefreshFences(testnats.Context(t))
					if stop := a.Err(); err != nil && !errors.Is(stop, store.ErrRestored) {
						t.Errorf("A's refresh stopped it with %v, want it stopped restored", stop)
					}
					return err
				}, proxy
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			install, proxy := row.install(t, r)
			snap := r.snapshot(t, native.MailboxStream)
			restored := fanouttest.FenceVersions(t, r.ops.Leader(native.MailboxStream), native.MailboxStream, subject)
			proxy.TakeSubjects(t)
			identity := proxy.Withhold(fanouttest.StreamInfo(native.MailboxStream), "")
			installed := make(chan error, 1)
			go func() { installed <- install() }()
			select {
			case err := <-installed:
				t.Fatalf("the install returned %v with no read of the identity of %s; the fence holds versions at %v, from %v",
					err, native.MailboxStream, fanouttest.FenceVersions(t, r.ops.Leader(native.MailboxStream), native.MailboxStream, subject), restored)
			case <-identity.Held():
			}
			r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "recovery-mailboxes")
			identity.Release()
			if err := testwait.Receive(t, "the install held at its identity read", installed); !errors.Is(err, store.ErrRestored) {
				t.Fatalf("the install across the restore: %v, want it stopped restored", err)
			}
			if sent := proxy.TakeSubjects(t); slices.Contains(sent, fanouttest.MailboxDelete) {
				t.Fatalf("the install sent a delete into the restored %s: %v", native.MailboxStream, sent)
			}
			if got := fanouttest.FenceVersions(t, r.ops.Leader(native.MailboxStream), native.MailboxStream, subject); !slices.Equal(got, restored) {
				t.Fatalf("the restored fence holds versions at %v after the install, want the restored ones at %v", got, restored)
			}
		})
	}
}

// An owner that recovered in place from a restore of ENVOY_MAILBOXES under a new identity, its
// fences found still its own (CopyWriter.RecoverInPlace), takes that identity as the one its fence
// deletes there are sent under: its next refresh deletes the mailbox-fence version it replaced in
// the restored stream, and the fence holds the new version alone.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAnOwnerRecoveredInPlaceRefreshesItsMailboxFenceUnderTheRestoredIdentity(t *testing.T) {
	const p = 0
	r := startRestoreRig(t)
	a, aConn, aProxy := r.acquireReconnecting(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")
	holdWriter(t, aConn, aProxy)
	if found, err := aw.Restored(testnats.Context(t)); err != nil || !found {
		t.Fatalf("A's writer reports a restore since its last read: %t, %v; want one", found, err)
	}
	if _, err := aw.RecoverInPlace(testnats.Context(t), protocol.Position{StreamID: r.streamID(t, bus.Stream)}); err != nil {
		t.Fatalf("A's recovery in place: %v", err)
	}
	replaced := a.MailboxFence().Seq
	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's refresh after its recovery in place: %v", err)
	}
	fanouttest.RequireNewVersionAlone(t, r.ops.Leader(native.MailboxStream), native.MailboxStream, native.MailboxFenceSubject(p), replaced)
}
