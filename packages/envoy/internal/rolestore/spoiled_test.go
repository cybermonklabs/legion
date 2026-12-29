package rolestore_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const role = "ACME.reviewer"

const (
	planted     = "PLANTED"
	hiddenBytes = "After: the empty line\r\n\r\n"
)

type answer struct{ header, after, subject, request string }

const (
	lastPlanted = `{"last_by_subj":"planted.record"}`
	directRead  = "$JS.API.DIRECT.GET." + planted
)

var answers = map[string]answer{
	"an error":                         {"", "", "$JS.API.STREAM.INFO.NOBODY", ""},
	"an empty not found":               {"Planted: yes", "", directRead, `{"last_by_subj":"nobody"}`},
	"a copied record":                  {"Planted: yes", "", directRead, lastPlanted},
	"a copied record, hidden":          {"Planted: yes", hiddenBytes, directRead, lastPlanted},
	"a copied record without a header": {"Planted: yes", "", directRead, `{"last_by_subj":"planted.record","no_hdr":true}`},
	"a copied removal":                 {"KV-Operation: DEL", "", directRead, lastPlanted},
	"a copied removal, hidden":         {"KV-Operation: DEL", hiddenBytes, directRead, lastPlanted},
	"a republished record, hidden":     {"Planted: yes", hiddenBytes, "", ""},
}

func spoiledValues(t *testing.T, r *rig, client *nats.Conn) {
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})

	t.Run("each key gets its last good value", func(t *testing.T) { lastGoodStandsAgain(t, r, client) })
	t.Run("a role keeps its holder", func(t *testing.T) { roleKeepsItsHolder(t, r, client) })
	t.Run("a newer value comes during the repair", func(t *testing.T) { newerValueStays(t, r) })
	t.Run("a repair that dies loses no good value", func(t *testing.T) { deadRepairLosesNothing(t, r) })
	t.Run("of two claims one wins", func(t *testing.T) { oneOfTwoClaimsWins(t, r, client) })
	t.Run("a deletion", func(t *testing.T) { deletionStands(t, r, client) })
	t.Run("a roll-up", func(t *testing.T) { rollUpDeletesNothing(t, r, client) })
	t.Run("nobody knows the last good one", func(t *testing.T) { nothingIsWritten(t, r, client) })
	t.Run("an answer of which no good one is left", func(t *testing.T) { anAnswerIsHandedOver(t, r, client) })
	t.Run("the copy of the leases", func(t *testing.T) { copyHasTheLastGood(t, r, client) })
	t.Run("a lease that the copy cannot read", func(t *testing.T) { copyHidesNoRole(t, r, client) })
	t.Run("the list of private projects", func(t *testing.T) { privateStaysPrivate(t, r, client) })
	t.Run("a reader without the right to write", func(t *testing.T) { readerWritesNothing(t, r) })
}

// Both values over the good one name what they replaced, so the good one could be found and deleted to make room.
func deadRepairLosesNothing(t *testing.T, r *rig) {
	r.empty(t, leasesStream)
	good := storetest.Record("good")
	r.put(t, bus.RoleLeasesBucket, role, good)
	for range rolestore.KeptValues - 1 {
		r.put(t, bus.RoleLeasesBucket, role, []byte("no record"))
	}
	dead := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bus.RoleLeasesBucket+"."+role)
	dead.Arm(1000)
	if record, err := r.bucket(t, r.client(t, dead.URL()), bus.RoleLeasesBucket).Read(testwait.Context(t), role); err == nil {
		t.Fatalf("the repair whose write is lost ends with %+v", record)
	}
	record, err := r.bucket(t, r.client(t, r.cluster.URL()), bus.RoleLeasesBucket).Read(testwait.Context(t), role)
	if err != nil || !bytes.Equal(record.Value, good) {
		t.Errorf("then the lease is %q (%v), want the good value", record.Value, err)
	}
}

func newerValueStays(t *testing.T, r *rig) {
	r.empty(t, leasesStream)
	older, newer := storetest.Record("older"), storetest.Record("newer")
	r.put(t, bus.RoleLeasesBucket, role, older)
	r.spoil(t, leasesStream, role, "an error")
	spoiled := r.last(t, leasesStream)
	written := false
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), leaseReads, func(request []byte) ([]byte, error) {
		if !written && bytes.Contains(request, []byte("next_by_subj")) && bytes.Contains(request, fmt.Appendf(nil, `"seq":%d`, spoiled)) {
			written = true
			r.put(t, bus.RoleLeasesBucket, role, newer)
		}
		return request, nil
	})
	record, err := r.bucket(t, r.client(t, relay.URL()), bus.RoleLeasesBucket).Read(testwait.Context(t), role)
	if err != nil || !bytes.Equal(record.Value, newer) {
		t.Errorf("the read that repairs gets %q (%v), want the newer value", record.Value, err)
	}
	last, err := r.js.GetLastMsg(leasesStream, "$KV."+bus.RoleLeasesBucket+"."+role)
	if err != nil || !bytes.Equal(last.Data, newer) {
		t.Errorf("then the bucket holds %+v (%v), want the newer value", last, err)
	}
	if !written {
		t.Error("the newer value did not come during the repair")
	}
}

func lastGoodStandsAgain(t *testing.T, r *rig, client *nats.Conn) {
	older := storetest.Record("older")
	foreign := []byte(`{ "v": 2, "held": "otherwise" }`)
	for name, c := range map[string]struct {
		bucket, key string
		values      [][]byte
	}{
		"a lease":                     {bus.RoleLeasesBucket, role, [][]byte{older, storetest.Record("lease")}},
		"a lease of another release":  {bus.RoleLeasesBucket, role, [][]byte{older, foreign}},
		"a link":                      {bus.RoleSuccessionBucket, rolelease.Link{Session: "ses_2", Replaced: "ses_1"}.Key(), [][]byte{older, storetest.Record("link")}},
		"the key of a suspended role": {bus.RoleSuccessionBucket, rolelease.SuspendedKey(rolelease.Role{Project: "ACME", Name: "reviewer"}), [][]byte{older, storetest.Record("key")}},
		"the secret of the wakes":     {bus.RoleSuccessionBucket, "wake-key", [][]byte{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)}},
		"the record of a group":       {bus.RoleGroupsBucket, bus.RoleGroupSmall, [][]byte{older, storetest.Record("group")}},
		"an answer to a suspend mark": {bus.RoleSuccessionBucket, native.MarkKindRoles + ".owner-1.ses_1", [][]byte{
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","state":"none"}`),
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","state":"waits","since":"2026-12-28T04:00:00Z"}`),
		}},
		"an answer of a later release": {bus.RoleSuccessionBucket, native.MarkKindRoles + ".owner-1.ses_1", [][]byte{
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","state":"none"}`),
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","state":{"kind":"later"}}`),
		}},
		"a role with the secret's name": {bus.RoleLeasesBucket, "wake-key", [][]byte{older, storetest.Record("lease")}},
	} {
		for answer := range answers {
			if name != "a lease" && answer != "a copied record, hidden" {
				continue
			}
			t.Run(name+" under "+answer, func(t *testing.T) {
				stream := "KV_" + c.bucket
				t.Cleanup(func() { r.empty(t, stream) })
				r.empty(t, stream)
				for _, value := range c.values {
					r.put(t, c.bucket, c.key, value)
				}
				want := c.values[len(c.values)-1]
				r.spoil(t, stream, c.key, answer)
				spoiled := r.last(t, stream)
				record, err := r.bucket(t, client, c.bucket).Read(t.Context(), c.key)
				if err != nil || !record.Found || !bytes.Equal(record.Value, want) || record.Revision <= spoiled {
					t.Fatalf("it is read as %+v (%v), want %q past revision %d", record, err, want, spoiled)
				}
				newest, err := r.js.GetLastMsg(stream, "$KV."+c.bucket+"."+c.key)
				if err != nil || newest.Sequence != record.Revision || !bytes.Equal(newest.Data, want) {
					t.Errorf("then the store has %+v (%v), want %q at revision %d", newest, err, want, record.Revision)
				}
			})
		}
	}
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
}

func roleKeepsItsHolder(t *testing.T, r *rig, client *nats.Conn) {
	for answer := range answers {
		t.Run("under "+answer, func(t *testing.T) {
			r.empty(t, leasesStream, linksStream)
			log, registry := new(logtest.Buffer), metrics.New()
			signals := roleservice.NewSignals(registry)
			engine := func() *roleservice.Engine {
				return engineOn(r.openWith(t, client, signals, slog.New(slog.NewTextHandler(log, nil))), signals)
			}
			first := engine().Claim(t.Context(), agent("ses_1"), claim)
			if first.Result != native.RoleClaimResultHeld {
				t.Fatalf("the first claim hears %+v", first)
			}
			r.forge(t, leasesStream, role, answer, r.leaseFor(t, "ses_2"))
			r.spoil(t, groupsStream, bus.RoleGroupSmall, answer)
			r.spoil(t, groupsStream, bus.RoleGroupRest, answer)
			after := engine()
			holders := testwait.Until(t, "the holders to be known", func() (native.RoleHoldersAnswer, bool) {
				got := after.Holders(t.Context(), native.RoleHoldersRequest{})
				return got, got.Result == native.RoleHoldersResultPage
			})
			if len(holders.Holders) != 1 || holders.Holders[0].Session != "ses_1" {
				t.Errorf("the holders are %+v, want ses_1 alone", holders.Holders)
			}
			if got := after.Claim(t.Context(), agent("ses_2"), claim); got.Result != native.RoleClaimResultRefused {
				t.Errorf("a second session's claim hears %+v, want refused", got)
			}
			if got := after.Claim(t.Context(), agent("ses_1"), claim); got.Result != first.Result || got.HolderEpoch != first.HolderEpoch {
				t.Errorf("the holder's repeated claim hears %+v, want %+v", got, first)
			}
			for bucket, key := range map[string]string{bus.RoleLeasesBucket: role, bus.RoleGroupsBucket: bus.RoleGroupRest} {
				alarm := log.Lines("key=" + key)
				if !strings.Contains(alarm, "level=ERROR") || !strings.Contains(alarm, "bucket="+bucket) {
					t.Errorf("the log says %q of %s in %s, want an error", alarm, key, bucket)
				}
			}
			if text := log.String(); strings.Contains(text, "io.nats") || strings.Contains(text, "claimed_at") {
				t.Errorf("the log has a value: %s", text)
			}
			const replaced = "envoy_role_service_foreign_messages_total"
			if text := string(registry.Text(replaced)); !strings.Contains(text, replaced+" 3\n") {
				t.Errorf("the signal says %q, want the 3 replaced values", text)
			}
		})
	}
}

func (r *rig) leaseFor(t *testing.T, session string) []byte {
	t.Helper()
	stored, err := r.js.GetLastMsg(leasesStream, "$KV."+bus.RoleLeasesBucket+"."+role)
	if err != nil {
		t.Fatal(err)
	}
	named := rolelease.Role{Project: "ACME", Name: "reviewer"}
	lease, err := rolelease.DecodeLease(named, stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	holder := *lease.Holder
	holder.Session = session
	lease.Holder, lease.Epoch = &holder, lease.Epoch+1
	forged, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	return forged
}

func oneOfTwoClaimsWins(t *testing.T, r *rig, client *nats.Conn) {
	r.empty(t, leasesStream, linksStream)
	fast := engineOn(r.open(t, client), nil)
	before := fast.Claim(t.Context(), agent("ses_1"), claim)
	released := fast.Release(t.Context(), agent("ses_1"), native.RoleReleaseRequest{Mode: native.RoleReleaseModeRelease,
		HeldRole: native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: before.HolderEpoch}})
	if released.Result != native.RoleEndResultDone {
		t.Fatalf("the release hears %+v after %+v", released, before)
	}
	r.spoil(t, leasesStream, role, "an error")

	var once sync.Once
	var first native.RoleClaimAnswer
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bus.RoleLeasesBucket+"."+role, func(data []byte) ([]byte, error) {
		once.Do(func() { first = fast.Claim(t.Context(), agent("ses_2"), claim) })
		return data, nil
	})
	second := engineOn(r.open(t, r.client(t, relay.URL())), nil).Claim(t.Context(), agent("ses_3"), claim)
	once.Do(func() { t.Error("the second claim wrote nothing") })
	if first.Result != native.RoleClaimResultHeld || second.Result != native.RoleClaimResultRefused {
		t.Errorf("the claims hear %+v and %+v, want held and refused", first, second)
	}
	if again := fast.Claim(t.Context(), agent("ses_2"), claim); again.Result != native.RoleClaimResultHeld || again.HolderEpoch != first.HolderEpoch {
		t.Errorf("the winner's repeated claim hears %+v, want epoch %d", again, first.HolderEpoch)
	}
}

func deletionStands(t *testing.T, r *rig, client *nats.Conn) {
	r.empty(t, leasesStream)
	bucket := r.bucket(t, client, bus.RoleLeasesBucket)
	r.put(t, bus.RoleLeasesBucket, role, storetest.Record("held"))
	if landed, err := bucket.Delete(t.Context(), role, r.last(t, leasesStream)); err != nil || !landed {
		t.Fatalf("the delete: %t (%v)", landed, err)
	}
	for answer := range answers {
		r.spoil(t, leasesStream, role, answer)
		if record, err := bucket.Read(t.Context(), role); err != nil || record.Found || record.Revision != 0 {
			t.Errorf("the deleted key is read as %+v (%v) under %s", record, err, answer)
		}
	}
	if keys, err := bucket.Keys(t.Context(), ">"); err != nil || len(keys) > 0 {
		t.Errorf("then the bucket lists %q (%v), want none", keys, err)
	}
}

func rollUpDeletesNothing(t *testing.T, r *rig, client *nats.Conn) {
	r.empty(t, leasesStream, linksStream)
	engine := engineOn(r.open(t, client), nil)
	if got := engine.Claim(t.Context(), agent("ses_1"), claim); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("the first claim hears %+v", got)
	}
	for bucket, key := range map[string]string{bus.RoleSuccessionBucket: "wake-key", bus.RoleOutcomesBucket: "one"} {
		r.put(t, bucket, key, bytes.Repeat([]byte{1}, 32))
	}
	aimed := 0
	for _, header := range []string{nats.MsgRollup + ": " + nats.MsgRollupAll, nats.MsgRollup + ": " + nats.MsgRollupSubject, nats.MsgTTLHdr + ": 1s"} {
		for _, hidden := range []string{"", hiddenBytes} {
			r.plant(t, "planted.record", answer{header: header, after: hidden}, 0, storetest.Record("copied"))
			for _, stream := range []string{leasesStream, linksStream, groupsStream, outcomesStream} {
				aimed++
				before := r.stored(t, stream)
				if err := r.conn.PublishRequest(directRead, "$KV."+strings.TrimPrefix(stream, "KV_")+".aimed", []byte(lastPlanted)); err != nil {
					t.Fatal(err)
				}
				after := fmt.Sprintf("after.%d", aimed)
				r.spoil(t, stream, after, "an error")
				before[after] = 1
				if now := r.stored(t, stream); !maps.Equal(now, before) {
					t.Errorf("%q aimed at %s: it holds %v, want %v", header+hidden, stream, now, before)
				}
			}
		}
	}
	if got := engine.Claim(t.Context(), agent("ses_2"), claim); got.Result != native.RoleClaimResultRefused {
		t.Errorf("then a second session's claim hears %+v, want refused", got)
	}
}

func (r *rig) stored(t *testing.T, stream string) map[string]uint64 {
	t.Helper()
	prefix := "$KV." + strings.TrimPrefix(stream, "KV_") + "."
	info, err := r.js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: prefix + ">"})
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]uint64{}
	for subject, values := range info.State.Subjects {
		keys[strings.TrimPrefix(subject, prefix)] = values
	}
	return keys
}

func nothingIsWritten(t *testing.T, r *rig, client *nats.Conn) {
	const unreadable = "envoy_role_service_unreadable_records_total"
	spoiled := func(t *testing.T) { r.spoil(t, leasesStream, role, "an error") }
	for name, over := range map[string][]func(t *testing.T){
		"three spoiled values": {spoiled, spoiled, spoiled},
		"a record of another release": {func(t *testing.T) {
			r.put(t, bus.RoleLeasesBucket, role, []byte(`{"v":2,"held":"otherwise"}`))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, leasesStream, linksStream)
			if got := engineOn(r.open(t, client), nil).Claim(t.Context(), agent("ses_1"), claim); got.Result != native.RoleClaimResultHeld {
				t.Fatalf("the first claim hears %+v", got)
			}
			for _, put := range over {
				put(t)
			}
			registry := metrics.New()
			signals := roleservice.NewSignals(registry)
			stores := r.openWith(t, client, signals, slog.New(slog.DiscardHandler))
			last := r.last(t, leasesStream)
			if got := engineOn(stores, signals).Claim(t.Context(), agent("ses_2"), claim); got.Result != native.RoleClaimResultUnavailable {
				t.Errorf("a claim hears %+v, want unavailable", got)
			}
			if after := r.last(t, leasesStream); after != last {
				t.Errorf("the claim wrote: the stream went from %d to %d", last, after)
			}
			if text := string(registry.Text(unreadable)); strings.Contains(text, unreadable+" 0\n") {
				t.Errorf("the signal says %q, want that it counted", text)
			}
		})
	}
}

// Three values are all that a key keeps. An answer of which none is good comes with an empty value, and at the revision
// that a delete and a write need.
func anAnswerIsHandedOver(t *testing.T, r *rig, client *nats.Conn) {
	key := native.MarkKindRoles + ".owner-1.ses_1"
	none := []byte(`{"id":"0123456789abcdef0123456789abcdef","state":"none"}`)
	t.Run("an id of another form is none", func(t *testing.T) {
		r.empty(t, linksStream)
		t.Cleanup(func() { r.empty(t, linksStream) })
		r.put(t, bus.RoleSuccessionBucket, key, none)
		r.put(t, bus.RoleSuccessionBucket, key, []byte(`{"id":"0123456789abcdef","state":"none"}`))
		if record, err := r.bucket(t, client, bus.RoleSuccessionBucket).Read(t.Context(), key); err != nil || !bytes.Equal(record.Value, none) {
			t.Errorf("the key is read as %q (%v), want the last good answer %q", record.Value, err, none)
		}
	})
	for name, act := range map[string]func(b *rolestore.Bucket, read uint64) (bool, error){
		"and is deleted":  func(b *rolestore.Bucket, read uint64) (bool, error) { return b.Delete(t.Context(), key, read) },
		"and is replaced": func(b *rolestore.Bucket, read uint64) (bool, error) { return b.Write(t.Context(), key, none, read) },
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, linksStream)
			t.Cleanup(func() { r.empty(t, linksStream) })
			r.put(t, bus.RoleSuccessionBucket, key, none)
			for range rolestore.KeptValues {
				r.spoil(t, linksStream, key, "an error")
			}
			bucket := r.bucket(t, client, bus.RoleSuccessionBucket)
			record, err := bucket.Read(t.Context(), key)
			if err != nil || !record.Found || len(record.Value) != 0 || record.Revision != r.last(t, linksStream) {
				t.Fatalf("it is read as %+v (%v), want an empty value at revision %d", record, err, r.last(t, linksStream))
			}
			newer := []byte(`{"id":"fedcba9876543210fedcba9876543210","state":"none"}`)
			if landed, err := bucket.Write(t.Context(), key, newer, record.Revision); !landed || err != nil {
				t.Fatalf("another replica's write lands: %v, %v", landed, err)
			}
			if landed, _ := act(bucket, record.Revision); landed {
				t.Error("the act lands over a newer write")
			}
			if left, err := bucket.Read(t.Context(), key); err != nil || !bytes.Equal(left.Value, newer) {
				t.Errorf("after the newer write it is read as %+v (%v)", left, err)
			}
			for range rolestore.KeptValues {
				r.spoil(t, linksStream, key, "an error")
			}
			if record, err = bucket.Read(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			if landed, err := act(bucket, record.Revision); !landed || err != nil {
				t.Fatalf("the act lands: %v, %v", landed, err)
			}
			after, err := bucket.Read(t.Context(), key)
			if err != nil || after.Found != (name == "and is replaced") || after.Found && !bytes.Equal(after.Value, none) {
				t.Errorf("then it is read as %+v (%v)", after, err)
			}
		})
	}
}

func copyHasTheLastGood(t *testing.T, r *rig, client *nats.Conn) {
	const operators = "hold.barrier"
	r.empty(t, leasesStream)
	leaseOf := func(name string, epoch uint64) string {
		text, err := rolelease.EncodeLease(rolelease.Lease{Role: rolelease.Role{Project: "ACME", Name: name}, Epoch: epoch, ReleasedAt: time.UnixMilli(1)})
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	want := map[string]string{"ACME.reviewer": leaseOf("reviewer", 1), "ACME.architect": leaseOf("architect", 1), "ACME.tester": leaseOf("tester", 1), operators: "raised"}
	for key, value := range want {
		r.put(t, bus.RoleLeasesBucket, key, []byte(value))
	}
	seen := rolestore.NewSeen(time.Now)
	follow := func() roleservice.HeldLeases {
		stores, end, err := rolestore.Open(testwait.Context(t), client, client, seen, nil, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(end)
		return stores.Held
	}
	whole := func(held roleservice.HeldLeases) map[string][]byte {
		return testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
			all, err := held.All(t.Context())
			return all, err == nil
		})
	}
	held := follow()
	r.spoil(t, leasesStream, "ACME.reviewer", "an error")
	r.spoil(t, leasesStream, "ACME.architect", "a copied record without a header")
	r.spoil(t, leasesStream, "ACME.tester", "a copied record, hidden")
	all := whole(held)
	for key, value := range want {
		if string(all[key]) != value {
			t.Errorf("the copy has %q under %s, want %q", all[key], key, value)
		}
		if newest, err := r.js.GetLastMsg(leasesStream, "$KV."+bus.RoleLeasesBucket+"."+key); err != nil || string(newest.Data) != value {
			t.Errorf("then the store has %+v (%v) under %s, want %q", newest, err, key, value)
		}
	}

	reads, err := r.conn.SubscribeSync("$JS.API.STREAM.MSG.GET." + leasesStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	next := leaseOf("tester", 2)
	r.put(t, bus.RoleLeasesBucket, "ACME.tester", []byte(next))
	if again := whole(follow()); string(again["ACME.tester"]) != next || len(again) != len(want) {
		t.Errorf("the next connection's copy is %q", again)
	}
	if err := r.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := reads.Pending(); err != nil || n != 2 {
		t.Errorf("the leader was asked for %d values (%v), want 2: the one that the write above replaced, and the new one", n, err)
	}
	if err := reads.Unsubscribe(); err != nil {
		t.Fatal(err)
	}

	for range rolestore.KeptValues {
		r.spoil(t, leasesStream, "ACME.architect", "an error")
	}
	left := whole(follow())
	if value, there := left["ACME.architect"]; !there || value != nil || len(left) != len(want) || string(left["ACME.reviewer"]) != want["ACME.reviewer"] {
		t.Errorf("beside a lease that nobody can know the copy is %q, want it without a value and the others as they are", left)
	}
}

func copyHidesNoRole(t *testing.T, r *rig, client *nats.Conn) {
	r.empty(t, leasesStream)
	r.put(t, bus.RoleLeasesBucket, role, storetest.Record("held"))
	blind := r.open(t, r.clientAs(t, r.cluster.URL(), r.blind)).Held
	testwait.Until(t, "the copy to ask for the lease in vain", func() (error, bool) {
		all, err := blind.All(t.Context())
		if err == nil {
			t.Fatalf("a copy that could not read a lease is whole, with %q", all)
		}
		return err, strings.Contains(err.Error(), "STREAM.MSG.GET")
	})
	held := r.open(t, client).Held
	all := testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
		all, err := held.All(t.Context())
		return all, err == nil
	})
	if string(all[role]) != string(storetest.Record("held")) {
		t.Errorf("a copy that can read the lease has %q", all)
	}
}

func privateStaysPrivate(t *testing.T, r *rig, client *nats.Conn) {
	const synced = bus.PrivateProjectsSyncedKey
	copied := answers["a copied record"]
	copied.header = nats.MsgRollup + ": " + nats.MsgRollupAll
	for name, c := range map[string]struct {
		key    string
		answer answer
		want   rolelease.Answer
	}{
		"a copied removal of its key":                            {"ACME", answers["a copied removal"], rolelease.No},
		"a hidden removal of its key":                            {"ACME", answers["a copied removal, hidden"], rolelease.No},
		"a copied mark that the list is whole":                   {synced, answers["a copied record"], rolelease.Unknown},
		"a copied mark that takes every other key from the list": {synced, copied, rolelease.Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, projectsStream)
			rolestoretest.Private(t, r.conn, "ACME")
			r.store(t, projectsStream, c.key, c.answer, []byte("private"))
			if got := r.open(t, client).Projects.Public(t.Context(), "ACME"); got != c.want {
				t.Errorf("a private project is public: %v, want %v", got, c.want)
			}
		})
	}
}

func readerWritesNothing(t *testing.T, r *rig) {
	r.empty(t, groupsStream)
	good := storetest.Record("group")
	r.put(t, bus.RoleGroupsBucket, bus.RoleGroupSmall, good)
	r.spoil(t, groupsStream, bus.RoleGroupSmall, "an error")
	last := r.last(t, groupsStream)

	conn := r.clientAs(t, r.cluster.URL(), r.reader)
	js, err := bus.JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.RoleGroupsBucket)
	if err != nil {
		t.Fatal(err)
	}
	hasVersion := func(value []byte) bool { return bytes.Contains(value, []byte(`"v":`)) }
	got, newest, err := kv.LastGood(testwait.Context(t), bus.RoleGroupSmall, hasVersion)
	if err != nil || !bytes.Equal(got.Value, good) || newest != last {
		t.Errorf("the reader has %+v at %d (%v), want %q at %d", got, newest, err, good, last)
	}
	if after := r.last(t, groupsStream); after != last {
		t.Errorf("the reader wrote: the stream went from %d to %d", last, after)
	}
}

func (r *rig) last(t *testing.T, stream string) uint64 {
	t.Helper()
	info, err := r.js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r *rig) spoil(t *testing.T, stream, key, answer string) {
	t.Helper()
	r.forge(t, stream, key, answer, storetest.Record("copied"))
}

func (r *rig) forge(t *testing.T, stream, key, name string, record []byte) {
	t.Helper()
	r.store(t, stream, key, answers[name], record)
}

func (r *rig) store(t *testing.T, stream, key string, asked answer, record []byte) {
	t.Helper()
	before, at := r.last(t, stream), strings.TrimPrefix(stream, "KV_")+"."+key
	place := "planted.record"
	if asked.subject == "" {
		place = "planted.again." + at
	}
	if asked.header != "" {
		revision := uint64(0)
		switch newest, err := r.js.GetLastMsg(stream, "$KV."+at); {
		case err == nil:
			revision = newest.Sequence
		case !errors.Is(err, nats.ErrMsgNotFound):
			t.Fatal(err)
		}
		r.plant(t, place, asked, revision, record)
	}
	if asked.subject != "" {
		if err := r.conn.PublishRequest(asked.subject, "$KV."+at, []byte(asked.request)); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Until(t, "the hub's answer to lie under "+key, func() (uint64, bool) {
		last := r.last(t, stream)
		return last, last > before
	})
}

func (r *rig) plant(t *testing.T, subject string, asked answer, revision uint64, record []byte) {
	t.Helper()
	if err := r.js.DeleteStream(planted); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatal(err)
	}
	config := nats.StreamConfig{Name: planted, Subjects: []string{"planted.>"}, Replicas: 1, Storage: nats.MemoryStorage,
		AllowDirect: true, AllowRollup: true, AllowMsgTTL: true, FirstSeq: max(revision, 1)}
	r.cluster.CreateStream(t, config)
	if revision > 0 {
		if _, err := r.js.Publish(subject, nil); err != nil {
			t.Fatal(err)
		}
	}
	config.RePublish = &nats.RePublish{Source: "planted.again.>", Destination: "$KV.>"}
	if _, err := r.js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	before := r.last(t, planted)
	header := fmt.Sprintf("NATS/1.0\r\n%s\r\n%s: %d\r\n\r\n%s", asked.header, nats.ExpectedLastSubjSeqHdr, revision, asked.after)
	testnats.PublishHeaderBlock(t, r.cluster.Servers[0].URL(), "", subject, []byte(header), record)
	testwait.Until(t, "the planted record to be stored", func() (uint64, bool) {
		last := r.last(t, planted)
		return last, last > before
	})
}

func (r *rig) bucket(t *testing.T, client *nats.Conn, name string) *rolestore.Bucket {
	t.Helper()
	bucket, err := rolestore.OpenBucket(testwait.Context(t), client, name)
	if err != nil {
		t.Fatal(err)
	}
	return bucket
}

var claim = native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}

func agent(session string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person of " + session, Session: session, Projects: []string{"ACME"}}
}

func engineOn(stores roleservice.Stores, signals *roleservice.Signals) *roleservice.Engine {
	world := storetest.NewWorldOn(time.Now)
	for _, session := range []string{"ses_1", "ses_2", "ses_3"} {
		world.Seen(session, claim.ClientInstanceID)
	}
	mine := world.Stores()
	mine.Leases, mine.Links, mine.Groups, mine.Held = stores.Leases, stores.Links, stores.Groups, stores.Held
	return roleservice.New(mine, roleservice.Options{Now: time.Now, Logger: slog.New(slog.DiscardHandler), Signals: signals})
}
