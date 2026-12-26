//go:build natslive

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sourceVectorsFile is contextstate's shared vectors of Nats-Stream-Source values, which the Bazel
// target holds through //packages/envoy/internal/contextstate:source_origin_vectors, at the same
// path from this package's directory as from the module's.
const sourceVectorsFile = "../../contextstate/testdata/source_origin.json"

// vectorBucket is a ContextBucket whose source names prefix, and which holds no value.
type vectorBucket struct{ prefix string }

func (vectorBucket) Value(context.Context, string, uint64) ([]byte, bool, error) {
	return nil, false, nil
}

func (b vectorBucket) SourcePrefix(context.Context) (string, error) { return b.prefix, nil }

func (vectorBucket) SourceEpoch(context.Context) (uint64, error) { return 2, nil }

// Each of contextstate's shared vectors reads through the adapter's head reading as
// contextstate.ReadSourceOrigin reads it, under the prefix the vector's source names: a value the
// reader refuses is no record, one through no consumer is no record, since every head comes through
// an epoch's durable, and one through a consumer is a record at its revision of the epoch whose
// durable the vectors' hashes name.
func TestEverySharedSourceVectorReadsThroughTheHeadAdapter(t *testing.T) {
	data, err := os.ReadFile(sourceVectorsFile)
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Stream string `json:"stream"`
		Hashes []struct {
			Name string `json:"name"`
			Hash string `json:"hash"`
		} `json:"hashes"`
		Cases []struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			APIPrefix string `json:"api_prefix"`
			Origin    *struct {
				Revision     uint64 `json:"revision"`
				ConsumerHash string `json:"consumer_hash"`
			} `json:"origin"`
			Refused bool `json:"refused"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatalf("decode %s: %v", sourceVectorsFile, err)
	}
	if vectors.Stream != ContextRecordsStream || len(vectors.Cases) == 0 {
		t.Fatalf("%s names stream %q and %d cases; want %s and some", sourceVectorsFile, vectors.Stream, len(vectors.Cases), ContextRecordsStream)
	}
	epochs := map[string]uint64{}
	for _, hash := range vectors.Hashes {
		for epoch := uint64(1); epoch <= 2; epoch++ {
			if hash.Name == ContextHeadsConsumer(epoch) {
				epochs[hash.Hash] = epoch
			}
		}
	}
	if len(epochs) != 2 {
		t.Fatalf("%s names the hashes of %d of the first two epochs' consumers, want both: %+v", sourceVectorsFile, len(epochs), vectors.Hashes)
	}
	for _, c := range vectors.Cases {
		t.Run(c.Name, func(t *testing.T) {
			h := NewHeadRecords(vectorBucket{prefix: c.APIPrefix}, 2)
			at, ok, err := h.sourced(t.Context(), map[string][]string{streamSourceHeader: {c.Value}})
			if err != nil {
				t.Fatalf("read %q under %q: %v", c.Value, c.APIPrefix, err)
			}
			switch {
			case c.Refused, c.Origin.ConsumerHash == "":
				if ok {
					t.Fatalf("read %q under %q as %+v, want no record", c.Value, c.APIPrefix, at)
				}
			default:
				if want := (SourcedHead{Epoch: epochs[c.Origin.ConsumerHash], Revision: c.Origin.Revision}); !ok || at != want {
					t.Fatalf("read %q under %q as %+v, %v; want the record %+v", c.Value, c.APIPrefix, at, ok, want)
				}
			}
		})
	}
}

type metadataOnlyBucket struct {
	t   *testing.T
	err error
}

func (b metadataOnlyBucket) Value(context.Context, string, uint64) ([]byte, bool, error) {
	b.t.Fatal("reading head metadata hydrated a context's authority or topic text")
	return nil, false, nil
}

func (b metadataOnlyBucket) SourcePrefix(context.Context) (string, error) { return "", b.err }

func (b metadataOnlyBucket) SourceEpoch(context.Context) (uint64, error) { return 0, b.err }

func TestHeadMetadataPreservesHeadAndSourceWithoutHydratingContext(t *testing.T) {
	identity := listenerwire.CatchupHeadIdentity{Origin: "records"}
	head := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: "0123456789abcdef0123456789abcdef", Identity: identity, Accepted: []string{},
			Watermark: listenerwire.CatchupHeadWatermark{
				MailboxStreamID: "mailboxes", ContextWatermark: native.ContextWatermark{At: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)},
			},
		},
		Follows: []string{}, Parts: 1,
		Change: listenerwire.CatchupHeadChange{
			ID: "0123456789abcdef0123456789abcdef", Identity: identity,
			Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{},
		},
	}
	for _, row := range []struct {
		name string
		head listenerwire.CatchupContextHead
	}{
		{name: "a registration whose own revision is null", head: head},
		{name: "a later head with an explicit registration revision", head: func() listenerwire.CatchupContextHead {
			h := head
			h.Registration.Identity.Revision = new(uint64(3))
			h.Change.Identity.Revision = new(uint64(5))
			return h
		}()},
		{name: "a retired head", head: func() listenerwire.CatchupContextHead {
			h := head
			h.StatusBefore, h.Status, h.Change.Kind = h.Status, listenerwire.CatchupStatusRetired, listenerwire.CatchupChangeRetirement
			return h
		}()},
		{name: "a kept loss", head: func() listenerwire.CatchupContextHead {
			h := head
			h.Lost = listenerwire.CatchupLostKept
			return h
		}()},
		{name: "a stale loss", head: func() listenerwire.CatchupContextHead {
			h := head
			h.Lost = listenerwire.CatchupLostStale
			return h
		}()},
	} {
		t.Run(row.name, func(t *testing.T) {
			data, err := listenerwire.EncodeCatchup(row.head)
			if err != nil {
				t.Fatal(err)
			}
			src := protocol.Source{Seq: 11, Subject: "notifications.envoy.context.ses_a.ctx", Data: data, Header: metadataSourceHeader(2)}
			adapter := NewHeadRecords(metadataOnlyBucket{t: t}, 2)
			rec, err := adapter.Head(t.Context(), src)
			if err != nil || rec == nil || rec.Epoch != 2 || rec.Revision != 7 || !reflect.DeepEqual(rec.Head, &row.head) {
				t.Fatalf("head metadata = %+v, %v; want epoch 2, revision 7, head %+v", rec, err, row.head)
			}
			if rec.Scope != nil || rec.Texts != nil || rec.Resolution != nil {
				t.Fatalf("head metadata hydrated context or resolved registration: %+v", rec)
			}
			value, ok, err := adapter.UnresolvedValue(t.Context(), src)
			if err != nil || !ok || value.Epoch == nil || *value.Epoch != 2 || value.Revision == nil || *value.Revision != 7 ||
				value.Status != listenerwire.FanoutContextStatus(row.head.Status) || value.Change != row.head.Change.ID || value.Cut != nil {
				t.Fatalf("held metadata = %+v, %t, %v; want the same head without a cut", value, ok, err)
			}
		})
	}
}

func metadataSourceHeader(epoch uint64) map[string][]string {
	return map[string][]string{streamSourceHeader: {
		fmt.Sprintf("KV_envoy_context_records:C=%s 7 $KV.envoy_context_records.h.*.*\f$KV.envoy_context_records.h.sync notifications.envoy.context.{{wildcard(1)}}.{{wildcard(2)}}\fnotifications.envoy.context.sync $KV.envoy_context_records.h.sync UbtuaqHp", contextstate.SourceHash(ContextHeadsConsumer(epoch))),
	}}
}

func TestHeadMetadataDistinguishesCreationRefusalAndUnreadableSource(t *testing.T) {
	unreadable := errors.New("source prefix is unreadable")
	for _, row := range []struct {
		name      string
		header    map[string][]string
		data      string
		prefixErr error
		wantErr   error
		creation  bool
	}{
		{name: "a creation record", header: metadataSourceHeader(1), data: `{"v":2,"create":true}`, creation: true},
		{name: "a malformed head", header: metadataSourceHeader(1), data: `{}`, wantErr: ErrHeadRefused},
		{name: "an unsourced message", data: `{}`},
		{name: "a delete marker", header: map[string][]string{kvOperationHeader: {"DEL"}}, data: `{}`},
		{name: "an unauthenticated origin", header: map[string][]string{streamSourceHeader: {"KV_other:C=pi0cInb0 7 source destination source UbtuaqHp"}}, data: `{}`},
		{name: "an unreadable source", header: metadataSourceHeader(1), data: `{}`, prefixErr: unreadable, wantErr: unreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			adapter := NewHeadRecords(metadataOnlyBucket{t: t, err: row.prefixErr}, 1)
			src := protocol.Source{Seq: 11, Subject: "notifications.envoy.context.ses_a.ctx", Header: row.header, Data: []byte(row.data)}
			rec, err := adapter.Head(t.Context(), src)
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("head error = %v; want %v", err, row.wantErr)
			}
			if row.creation {
				if rec == nil || rec.Head != nil || rec.Epoch != 1 || rec.Revision != 7 {
					t.Fatalf("creation metadata = %+v; want epoch 1, revision 7, no head", rec)
				}
			} else if rec != nil {
				t.Fatalf("head metadata = %+v; want no record", rec)
			}
			_, ok, err := adapter.UnresolvedValue(t.Context(), src)
			wantErr := row.wantErr
			if errors.Is(wantErr, ErrHeadRefused) {
				wantErr = nil
			}
			if ok || !errors.Is(err, wantErr) {
				t.Fatalf("held metadata = %t, %v; want no value, %v", ok, err, wantErr)
			}
		})
	}
}
