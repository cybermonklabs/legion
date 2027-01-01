package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestClaimCompensationRejectsServerCopiedChunkReplacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		copied bool
	}{
		{name: "server copied replacement", copied: true},
		{name: "ordinary replacement control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const role, claimant, source = "cleanup-chunk-replacement", "ses_cleanup_chunk_replacement", "ses_cleanup_chunk_copy_source"
			conn := kvchunktest.SmallPayloadNATS(t)
			reg, bucket := coldRegistry(t, conn)
			start := reg.now()
			registerBeforeClaim(t, reg, claimant, "losing-machine")
			interests := reg.interests()
			interestReads := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: bucket, leader: interests}}
			reg.watcher = kvwatch.New("interest registry", withTwin(interestReads, interests), interestCache{reg})
			roleReads := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: reg.roleKV.Legacy(), leader: reg.roleKV}}
			reg.roleKV = withTwin(roleReads, reg.roleKV)

			expected := Interest{
				SessionID: claimant, MachineID: "replacement-machine", Dir: "/replacement",
				UpdatedAt: start.Add(-time.Hour).UnixMilli(), Topics: []string{"notifications.cleanup.unrelated"},
				unknown: map[string]json.RawMessage{"future": json.RawMessage(`{"kept":true}`)},
			}
			replacementValue, err := encodeInterest(expected)
			if err != nil {
				t.Fatalf("encode the replacement registration: %v", err)
			}
			if _, err := bucket.Put(source, replacementValue); err != nil {
				t.Fatalf("store the server-copy source: %v", err)
			}
			initial := Interest{
				SessionID: claimant, MachineID: "initial-machine", Dir: "/initial",
				UpdatedAt: start.UnixMilli(), Topics: kvchunktest.Topics("cleanup-initial", 400),
			}
			initialValue, err := encodeInterest(initial)
			if err != nil {
				t.Fatalf("encode the initial chunked registration: %v", err)
			}
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream for independent inspection: %v", err)
			}

			var fixtureErr error
			var removed, initialRevision, firstHeadRead, replaced uint64
			missingObserved := false
			refusal := errors.New("the claim stopped before its write")
			sent := &beforeCleanupWrite{}
			_, _, claimErr := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID: claimant, MachineID: "losing-machine", Role: role, Sent: sent,
				BeforeTry: func(context.Context, RoleClaim) error {
					sent.before = func() {
						storeRoleClaim(t, roleReads.KeyValue, role, RoleClaim{
							HolderSessionID: claimant, ClaimedAt: start.UnixMilli(), RenewedAt: start.UnixMilli(),
							ClientInstanceID: roleClaimSecondInstance,
						})
						roleReads.beforeRead = func() {
							postRemoval, readErr := interests.GetFromLeader(testwait.Context(t), claimant)
							if readErr != nil {
								fixtureErr = fmt.Errorf("read the completed removal: %w", readErr)
								return
							}
							removedRow, decodeErr := decodeInterestValue(postRemoval.Value())
							if decodeErr != nil || slices.Contains(removedRow.Topics, contracts.RoleTopicPrefix+role) {
								fixtureErr = fmt.Errorf("the completed removal holds %+v, %v; want no role topic", removedRow, decodeErr)
								return
							}
							removed = postRemoval.Revision()
							written, _, writeErr := reg.putInterestAt(testwait.Context(t), claimant, initial, initialValue, removed, kvchunk.Layout{}, nil)
							if writeErr != nil || !written.Stored || !written.Layout.Chunked() {
								fixtureErr = fmt.Errorf("store the initial ordinary chunked registration: %+v, %v", written, writeErr)
								return
							}
							initialRevision = written.Revision
							missingChunk := written.Layout.Keys()[0]
							interestReads.read = func(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
								if key == claimant {
									head, headErr := interests.ReadFromLeader(ctx, key)
									if headErr != nil || head.Kind != bus.LeaderPut || head.Revision != initialRevision || !kvchunk.IsManifest(head.Value) {
										fixtureErr = fmt.Errorf("compensation's initial head is %+v, %v; want the ordinary manifest at %d", head, headErr, initialRevision)
										return nil, fixtureErr
									}
									firstHeadRead = head.Revision
								}
								if key == missingChunk {
									interestReads.read = nil
									if firstHeadRead != initialRevision {
										fixtureErr = fmt.Errorf("chunk assembly began without first reading the ordinary manifest at %d", initialRevision)
										return nil, fixtureErr
									}
									if deleteErr := bucket.Delete(missingChunk); deleteErr != nil {
										return nil, deleteErr
									}
									wantKind := bus.LeaderPut
									if tc.copied {
										replaced = testnats.ServerCopiesKey(t, conn, bus.InterestBucket, claimant, bus.InterestBucket, source)
										wantKind = bus.LeaderServerWritten
									} else {
										var putErr error
										replaced, putErr = bucket.Put(claimant, replacementValue)
										if putErr != nil {
											return nil, putErr
										}
									}
									head, headErr := interests.ReadFromLeader(ctx, claimant)
									if headErr != nil || head.Kind != wantKind || head.Revision != replaced || replaced <= initialRevision {
										fixtureErr = fmt.Errorf("the replacement head is %+v, %v; want kind %d at %d after %d", head, headErr, wantKind, replaced, initialRevision)
										return nil, fixtureErr
									}
									_, missingErr := interests.GetFromLeader(ctx, missingChunk)
									missingObserved = errors.Is(missingErr, natsgo.ErrKeyNotFound)
								}
								return interests.NewestFromLeader(ctx, key)
							}
							roleReads.readErr = errors.New("the post-removal ownership read failed")
						}
					}
					return refusal
				},
			})
			if !errors.Is(claimErr, refusal) || fixtureErr != nil || removed == 0 || firstHeadRead != initialRevision || replaced == 0 || !missingObserved {
				t.Fatalf("the refused claim did not reach the chunk-head transition: claim %v, fixture %v, removed %d, initial %d, read %d, replacement %d, missing %t",
					claimErr, fixtureErr, removed, initialRevision, firstHeadRead, replaced, missingObserved)
			}
			standing, err := interests.ReadFromLeader(testwait.Context(t), claimant)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := js.GetLastMsg("KV_"+bus.InterestBucket, testnats.KVSubject(bus.InterestBucket, claimant))
			if err != nil {
				t.Fatal(err)
			}
			row, revision, readErr := reg.FromLeader(testwait.Context(t), claimant)
			if tc.copied {
				if standing.Kind != bus.LeaderServerWritten || standing.Revision != replaced || raw.Sequence != replaced || !bytes.Equal(raw.Data, replacementValue) || raw.Header.Get(natsgo.JSStream) == "" {
					t.Errorf("compensation rewrote the server-copied registration: %+v, stored at %d; want untouched copy at %d", standing, raw.Sequence, replaced)
				}
				if !errors.Is(readErr, ErrMalformedInterest) || revision != replaced {
					t.Errorf("compensation accepted an unproved replacement: %+v at %d, %v", row, revision, readErr)
				}
				return
			}
			expected.Topics = []string{"notifications.cleanup.unrelated", contracts.RoleTopicPrefix + role}
			if standing.Kind != bus.LeaderPut || standing.Revision <= replaced || raw.Sequence != standing.Revision || readErr != nil || revision != standing.Revision || !reflect.DeepEqual(row, expected) {
				t.Errorf("ordinary replacement control holds kind %d, stored revision %d, row %+v at %d, %v; want %+v after replacement %d",
					standing.Kind, raw.Sequence, row, revision, readErr, expected, replaced)
			}
		})
	}
}
