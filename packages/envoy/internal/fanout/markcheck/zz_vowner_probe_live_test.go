//go:build natslive

package markcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestVownerProbeMarkStoreWrites(t *testing.T) {
	r := StartRig(t, RigOptions{})
	sub, err := r.Ops.AccountConn(nativeaccounts.StoreAccount).SubscribeSync("$KV.>")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const a, b = "ses_probe_a", "ses_probe_b"
	registerContexts(t, r, r.Context(a, 1, 1), r.Context(b, 1, 1))
	ownerMarkApplied(t, r, a)
	ownerMarkApplied(t, r, b)
	ctx := testnats.Context(t)
	if _, err := r.Owner.End(ctx, a, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("owner end: %v", err)
	}
	awaitEndedBy(t, r, a, native.MarkEndCaseA, 1)
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, b, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("operator end: %v", err)
	}
	awaitEndedBy(t, r, b, native.MarkEndCaseB, 2)
	time.Sleep(5 * time.Second)
	marksStream := "KV_" + native.MarksBucket
	for _, sid := range []string{a, b} {
		last, err := r.Ops.Leader(marksStream).LastBySubject(ctx, marksStream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
		if err != nil {
			t.Fatalf("read %s's record: %v", sid, err)
		}
		block, err := r.Ops.Leader(marksStream).StoredHeaderBlock(ctx, marksStream, last.Sequence)
		t.Logf("PROBE stored header block of %s's record at %d: %d B %q, err %v", sid, last.Sequence, len(block), block, err)
	}
	type form struct {
		n, maxHdr  int
		maxSubject string
		names      map[string]bool
		info       map[string]string
	}
	forms := map[string]*form{}
	for drainUntil := time.Now().Add(20 * time.Second); time.Now().Before(drainUntil); {
		msg, err := sub.NextMsg(2 * time.Second)
		if err != nil {
			break
		}
		tokens := strings.SplitN(msg.Subject, ".", 4)
		family := strings.Join(tokens[:min(3, len(tokens))], ".")
		fm := forms[family]
		if fm == nil {
			fm = &form{names: map[string]bool{}, info: map[string]string{}}
			forms[family] = fm
		}
		fm.n++
		if hdr := msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data); hdr > fm.maxHdr {
			fm.maxHdr, fm.maxSubject = hdr, msg.Subject
		}
		var names []string
		for name := range msg.Header {
			fm.names[name] = true
			names = append(names, name)
		}
		if raw := msg.Header.Get("Nats-Request-Info"); raw != "" {
			var fields map[string]any
			_ = json.Unmarshal([]byte(raw), &fields)
			var keys []string
			for k := range fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fm.info[strings.Join(keys, ",")] = raw
		}
		_ = names
	}
	families := make([]string, 0, len(forms))
	for family := range forms {
		families = append(families, family)
	}
	slices.Sort(families)
	for _, family := range families {
		fm := forms[family]
		names := make([]string, 0, len(fm.names))
		for name := range fm.names {
			names = append(names, name)
		}
		slices.Sort(names)
		t.Logf("PROBE %s: %d writes, largest header block %d B (on %s), header names %v, Nats-Request-Info forms %s", family, fm.n, fm.maxHdr, fm.maxSubject, names, fmt.Sprint(fm.info))
		stream := "KV_" + strings.Split(family, ".")[1]
		if last, err := r.Ops.Leader(stream).LastBySubject(ctx, stream, fm.maxSubject); err == nil {
			block, err := r.Ops.Leader(stream).StoredHeaderBlock(ctx, stream, last.Sequence)
			t.Logf("PROBE %s: stored header block of the last %s at %d: %d B %q, value %d B, err %v", family, fm.maxSubject, last.Sequence, len(block), block, len(last.Data), err)
		} else {
			t.Logf("PROBE %s: no stored message on %s now: %v", family, fm.maxSubject, err)
		}
	}
}
