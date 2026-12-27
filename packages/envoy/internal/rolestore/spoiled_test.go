package rolestore_test

import (
	"bytes"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const role = "ACME.reviewer"

// answers are what the hub can be made to store under a key, by whoever may ask it something. The last one
// has a version, since it copies a record.
var answers = map[string]struct{ subject, request string }{
	"an error":           {"$JS.API.STREAM.INFO.NOBODY", ""},
	"an empty not found": {"$JS.API.DIRECT.GET." + outcomesStream, `{"last_by_subj":"nobody"}`},
	"a copied record":    {"$JS.API.DIRECT.GET." + outcomesStream, `{"last_by_subj":"$KV.` + rolestore.OutcomesBucket + `.copied"}`},
}

func spoiledValues(t *testing.T, r *rig, client *bus.Client) {
	r.empty(t, outcomesStream)
	r.put(t, rolestore.OutcomesBucket, "copied", storetest.Record("copied"))
	r.cluster.AwaitStreamStored(t, "$G", outcomesStream, 3, r.last(t, outcomesStream))
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})

	t.Run("each key gets its last good value", func(t *testing.T) { lastGoodStandsAgain(t, r, client) })
	t.Run("a role keeps its holder", func(t *testing.T) { roleKeepsItsHolder(t, r, client) })
	t.Run("of two claims one wins", func(t *testing.T) { oneOfTwoClaimsWins(t, r, client) })
	t.Run("a deletion", func(t *testing.T) { deletionStands(t, r, client) })
	t.Run("nobody knows the last good one", func(t *testing.T) { nothingIsWritten(t, r, client) })
	t.Run("the copy of the leases", func(t *testing.T) { copyHasTheLastGood(t, r, client) })
	t.Run("a reader without the right to write", func(t *testing.T) { readerWritesNothing(t, r) })
}

func lastGoodStandsAgain(t *testing.T, r *rig, client *bus.Client) {
	older := storetest.Record("older")
	// A record of another release, in a form that this one would not write.
	foreign := []byte(`{ "v": 2, "held": "otherwise" }`)
	for name, c := range map[string]struct {
		bucket, key string
		values      [][]byte
	}{
		"a lease":                       {bus.RoleLeasesBucket, role, [][]byte{older, storetest.Record("lease")}},
		"a lease of another release":    {bus.RoleLeasesBucket, role, [][]byte{older, foreign}},
		"a link":                        {bus.RoleSuccessionBucket, rolelease.Link{Session: "ses_2", Replaced: "ses_1"}.Key(), [][]byte{older, storetest.Record("link")}},
		"the key of a suspended role":   {bus.RoleSuccessionBucket, rolelease.SuspendedKey(rolelease.Role{Project: "ACME", Name: "reviewer"}), [][]byte{older, storetest.Record("key")}},
		"the secret of the wakes":       {bus.RoleSuccessionBucket, "wake-key", [][]byte{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)}},
		"the record of a group":         {bus.RoleGroupsBucket, bus.RoleGroupSmall, [][]byte{older, storetest.Record("group")}},
		"a role with the secret's name": {bus.RoleLeasesBucket, "wake-key", [][]byte{older, storetest.Record("lease")}},
	} {
		for answer := range answers {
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

func roleKeepsItsHolder(t *testing.T, r *rig, client *bus.Client) {
	for answer := range answers {
		t.Run("under "+answer, func(t *testing.T) {
			r.empty(t, leasesStream, linksStream)
			log, registry := new(logtest.Buffer), metrics.New()
			signals := roleservice.NewSignals(registry)
			engine := func() *roleservice.Engine {
				return engineOn(r.openWith(t, client, signals, slog.New(slog.NewTextHandler(log, nil))))
			}
			first := engine().Claim(t.Context(), agent("ses_1"), claim)
			if first.Result != native.RoleClaimResultHeld {
				t.Fatalf("the first claim hears %+v", first)
			}
			r.spoil(t, leasesStream, role, answer)
			r.spoil(t, groupsStream, bus.RoleGroupSmall, answer)
			r.spoil(t, groupsStream, bus.RoleGroupRest, answer)
			after := engine()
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

// The second claim has read the spoiled lease and puts the last good one back when the first claim, which
// began later, has done both already.
func oneOfTwoClaimsWins(t *testing.T, r *rig, client *bus.Client) {
	r.empty(t, leasesStream, linksStream)
	fast := engineOn(r.open(t, client))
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
	second := engineOn(r.open(t, r.client(t, relay.URL()))).Claim(t.Context(), agent("ses_3"), claim)
	once.Do(func() { t.Error("the second claim wrote nothing") })
	if first.Result != native.RoleClaimResultHeld || second.Result != native.RoleClaimResultRefused {
		t.Errorf("the claims hear %+v and %+v, want held and refused", first, second)
	}
	if again := fast.Claim(t.Context(), agent("ses_2"), claim); again.Result != native.RoleClaimResultHeld || again.HolderEpoch != first.HolderEpoch {
		t.Errorf("the winner's repeated claim hears %+v, want epoch %d", again, first.HolderEpoch)
	}
}

func deletionStands(t *testing.T, r *rig, client *bus.Client) {
	bucket := r.bucket(t, client, bus.RoleLeasesBucket)
	bucket.MarkerLife = time.Second
	subject := "$KV." + bus.RoleLeasesBucket + "." + role
	for name, spoil := range map[string]func(t *testing.T){
		"is spoiled": func(t *testing.T) { r.spoil(t, leasesStream, role, "an error") },
		"is spoiled, and then its marker ends": func(t *testing.T) {
			r.spoil(t, leasesStream, role, "an error")
			testwait.Until(t, "the spoiled value to be alone", func() (uint64, bool) {
				info, err := r.js.StreamInfo(leasesStream, &nats.StreamInfoRequest{SubjectsFilter: subject})
				if err != nil {
					t.Fatal(err)
				}
				return info.State.Subjects[subject], info.State.Subjects[subject] == 1
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, leasesStream)
			r.put(t, bus.RoleLeasesBucket, role, storetest.Record("held"))
			if landed, err := bucket.Delete(t.Context(), role, r.last(t, leasesStream)); err != nil || !landed {
				t.Fatalf("the delete: %t (%v)", landed, err)
			}
			spoil(t)
			testwait.Until(t, "the key to have nothing any more", func() (roleservice.Record, bool) {
				record, err := bucket.Read(t.Context(), role)
				if err != nil || record.Found {
					t.Fatalf("the deleted key is read as %+v (%v)", record, err)
				}
				return record, record.Revision == 0
			})
		})
	}
}

func nothingIsWritten(t *testing.T, r *rig, client *bus.Client) {
	const unreadable = "envoy_role_service_unreadable_records_total"
	spoiled := func(t *testing.T) { r.spoil(t, leasesStream, role, "an error") }
	for name, c := range map[string]struct {
		over    []func(t *testing.T)
		counted bool
	}{
		"three spoiled values": {over: []func(t *testing.T){spoiled, spoiled, spoiled}, counted: true},
		"a record of another release": {over: []func(t *testing.T){func(t *testing.T) {
			r.put(t, bus.RoleLeasesBucket, role, []byte(`{"v":2,"held":"otherwise"}`))
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, leasesStream, linksStream)
			if got := engineOn(r.open(t, client)).Claim(t.Context(), agent("ses_1"), claim); got.Result != native.RoleClaimResultHeld {
				t.Fatalf("the first claim hears %+v", got)
			}
			for _, put := range c.over {
				put(t)
			}
			registry := metrics.New()
			stores := r.openWith(t, client, roleservice.NewSignals(registry), slog.New(slog.DiscardHandler))
			last := r.last(t, leasesStream)
			if got := engineOn(stores).Claim(t.Context(), agent("ses_2"), claim); got.Result != native.RoleClaimResultUnavailable {
				t.Errorf("a claim hears %+v, want unavailable", got)
			}
			if after := r.last(t, leasesStream); after != last {
				t.Errorf("the claim wrote: the stream went from %d to %d", last, after)
			}
			if text := string(registry.Text(unreadable)); strings.Contains(text, unreadable+" 0\n") == c.counted {
				t.Errorf("the signal says %q, want that it counted: %t", text, c.counted)
			}
		})
	}
}

func copyHasTheLastGood(t *testing.T, r *rig, client *bus.Client) {
	const operators = "hold.barrier"
	r.empty(t, leasesStream)
	want := map[string]string{"ACME.reviewer": string(storetest.Record("one")), "ACME.architect": string(storetest.Record("two")), operators: "raised"}
	for key, value := range want {
		r.put(t, bus.RoleLeasesBucket, key, []byte(value))
	}
	held := r.open(t, client).Held
	r.spoil(t, leasesStream, "ACME.reviewer", "an error")
	r.spoil(t, leasesStream, "ACME.architect", "an empty not found")
	all := testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
		all, err := held.All(t.Context())
		return all, err == nil
	})
	for key, value := range want {
		if string(all[key]) != value {
			t.Errorf("the copy has %q under %s, want %q", all[key], key, value)
		}
		if newest, err := r.js.GetLastMsg(leasesStream, "$KV."+bus.RoleLeasesBucket+"."+key); err != nil || string(newest.Data) != value {
			t.Errorf("then the store has %+v (%v) under %s, want %q", newest, err, key, value)
		}
	}
}

func readerWritesNothing(t *testing.T, r *rig) {
	r.empty(t, groupsStream)
	good := storetest.Record("group")
	r.put(t, bus.RoleGroupsBucket, bus.RoleGroupSmall, good)
	r.spoil(t, groupsStream, bus.RoleGroupSmall, "an error")
	last := r.last(t, groupsStream)

	conn := r.clientAs(t, r.cluster.URL(), r.reader).Connection()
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
	before := r.last(t, stream)
	asked := answers[answer]
	if err := r.conn.PublishRequest(asked.subject, "$KV."+strings.TrimPrefix(stream, "KV_")+"."+key, []byte(asked.request)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the hub's answer to lie under "+key, func() (uint64, bool) {
		last := r.last(t, stream)
		return last, last > before
	})
}

func (r *rig) bucket(t *testing.T, client *bus.Client, name string) *rolestore.Bucket {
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

// engineOn is an engine whose leases, links and groups are real. Every process of a test is seen.
func engineOn(stores roleservice.Stores) *roleservice.Engine {
	world := storetest.NewWorldOn(time.Now)
	for _, session := range []string{"ses_1", "ses_2", "ses_3"} {
		world.Seen(session, claim.ClientInstanceID)
	}
	mine := world.Stores()
	mine.Leases, mine.Links, mine.Groups = stores.Leases, stores.Links, stores.Groups
	return world.EngineOn(mine)
}
