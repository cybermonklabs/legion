package rolestore_test

import (
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var moved = time.UnixMilli(1_798_387_200_000).UTC()

// The stores hold what other programs write. These are the states in which no store of the service itself
// would leave them.
func TestRecordsOfOthers(t *testing.T) {
	r := start(t)
	client := r.client(t, r.cluster.URL())
	t.Run("groups", func(t *testing.T) { groupRecords(t, r, r.open(t, client).Groups) })
	t.Run("marks", func(t *testing.T) { marksThatCanBeMissing(t, r, r.open(t, client).Marks) })
	t.Run("projects", func(t *testing.T) { projectsWithoutAWholeList(t, r, client) })
	t.Run("changed while it is read", func(t *testing.T) { changedWhileRead(t, r) })
	t.Run("a kept answer", func(t *testing.T) { answerIsKept(t, r) })
	t.Run("notices", func(t *testing.T) { noticeWithoutItsStream(t, r, r.open(t, client).Notices) })
	t.Run("open", func(t *testing.T) { openRefuses(t, r, client) })
}

func groupRecords(t *testing.T, r *rig, records roleservice.GroupRecords) {
	const (
		small = `{"v":1,"side":"service","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":["ACME.reviewer"]}`
		rest  = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null}`
	)
	service, listener := roleservice.Group{Side: roleservice.SideService}, roleservice.Group{Side: roleservice.SideListener}
	inSmall := map[string]bool{"ACME.reviewer": true}
	for name, c := range map[string]struct {
		small, rest string // "" for none, "-" for a delete marker
		want        roleservice.Groups
		fails       bool
	}{
		"both are there":                {small: small, rest: rest, want: roleservice.Groups{Small: service, Rest: listener, InSmall: inSmall}},
		"the rest has none":             {small: small, want: roleservice.Groups{Small: service, InSmall: inSmall}},
		"the rest was deleted":          {small: small, rest: "-", want: roleservice.Groups{Small: service, InSmall: inSmall}},
		"the small group has none":      {rest: rest},
		"the small group was deleted":   {small: "-", rest: rest},
		"the small group is unreadable": {small: `{"v":2}`, rest: rest, fails: true},
		"the rest is unreadable":        {small: small, rest: small, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, claimsStream)
			for key, value := range map[string]string{bus.RoleGroupSmall: c.small, bus.RoleGroupRest: c.rest} {
				switch value {
				case "":
				case "-":
					r.drop(t, bus.RoleClaimBucket, key)
				default:
					r.put(t, bus.RoleClaimBucket, key, []byte(value))
				}
			}
			got, err := records.Read(t.Context())
			got.StoreTime = time.Time{}
			if (err != nil) != c.fails || !reflect.DeepEqual(got, c.want) {
				t.Errorf("the records are read as %+v (%v), want %+v and an error: %t", got, err, c.want, c.fails)
			}
		})
	}
}

func marksThatCanBeMissing(t *testing.T, r *rig, marks roleservice.Marks) {
	none := rolelease.Mark{Stands: rolelease.No}
	generation := func(t *testing.T, n uint64, ended bool) {
		t.Helper()
		value, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: n, Ended: ended})
		if err != nil {
			t.Fatal(err)
		}
		r.put(t, native.MarksBucket, native.ReconcileGenKey, value)
	}
	hold := func(key string) func(t *testing.T) {
		return func(t *testing.T) { r.put(t, native.MarksBucket, key, nil) }
	}
	for name, c := range map[string]struct {
		set func(t *testing.T)
		// want is the mark of ses_1, which has no record until set writes one. It is unknown with an error.
		want rolelease.Mark
		// standing says whether the standing marks can be listed.
		standing bool
	}{
		"nothing is missing":               {set: func(*testing.T) {}, want: none, standing: true},
		"fan-out never reconciled":         {set: func(t *testing.T) { r.empty(t, fanoutStream) }},
		"fan-out reconciled another store": {set: func(t *testing.T) { rolestoretest.Reconcile(t, r.conn, "marks-0", 3) }},
		"fan-out reconciled no store":      {set: func(t *testing.T) { rolestoretest.Reconcile(t, r.conn, "", 3) }},
		"the store has no identity": {set: func(t *testing.T) {
			info, err := r.js.StreamInfo(marksStream)
			if err != nil {
				t.Fatal(err)
			}
			info.Config.Metadata = nil
			testnats.UpdateStream(t, r.js, info.Config)
			rolestoretest.Reconcile(t, r.conn, "", 3)
			t.Cleanup(func() { r.lose(t, marksStream) })
		}},
		"a reconcile is under way":                     {set: func(t *testing.T) { generation(t, 3, false) }},
		"a later reconcile has ended":                  {set: func(t *testing.T) { generation(t, 4, true) }},
		"the generation was deleted":                   {set: func(t *testing.T) { r.drop(t, native.MarksBucket, native.ReconcileGenKey) }},
		"the store is held":                            {set: hold("hold.barrier")},
		"the store is held under the hold's id":        {set: hold("hold.barrier.hold-1")},
		"the session is held":                          {set: hold(native.HeldKeyPrefix + "ses_1")},
		"the key of a held session is a delete marker": {set: func(t *testing.T) { r.drop(t, native.MarksBucket, native.HeldKeyPrefix+"ses_1") }},
		"another session is held":                      {set: hold(native.HeldKeyPrefix + "ses_3"), want: none},
		"the mark is a delete marker":                  {set: func(t *testing.T) { r.drop(t, native.MarksBucket, markKey) }},
		"the mark is unreadable":                       {set: func(t *testing.T) { r.put(t, native.MarksBucket, markKey, []byte("{}")) }},
		"an older mark has ended, and a newer one can be missing": {set: func(t *testing.T) {
			rolestoretest.Mark(t, r.conn, "ses_1", "actor-1", 1, nil)
			rolestoretest.Resume(t, r.conn, "ses_1", moved)
			rolestoretest.Reconcile(t, r.conn, "marks-0", 3)
		}},
		"the ended mark was deleted, and its tombstone is left": {want: rolelease.Mark{Stands: rolelease.No, EndedAt: moved}, standing: true, set: func(t *testing.T) {
			value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &native.MarkTombstone{
				Owner: "host-1", Actor: "actor-1", Case: native.MarkEndCaseA, N: 1, DeletedAt: moved, Version: 2, Term: native.MarkTerm{Counter: 1, StreamID: "fanout-1"},
			}})
			if err != nil {
				t.Fatal(err)
			}
			r.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+"ses_1", value)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, marksStream, fanoutStream)
			r.reconciled(t, 3)
			generation(t, 3, true)
			other := rolelease.Mark{Stands: rolelease.Yes, Number: 2, Actor: "actor-2", Lane: rolestoretest.MarkLane}
			r.mark(t, "ses_2", other)
			c.set(t)
			unknown := c.want.Stands == rolelease.Unknown
			if got, err := marks.Read(t.Context(), "ses_1"); (err != nil) != unknown || !reflect.DeepEqual(got, c.want) {
				t.Errorf("the mark is read as %+v (%v), want %+v", got, err, c.want)
			}
			if got, err := marks.Read(t.Context(), "ses_2"); err != nil || !reflect.DeepEqual(got, other) {
				t.Errorf("the mark that stands is read as %+v (%v)", got, err)
			}
			all, err := marks.Standing(t.Context())
			if c.standing && !reflect.DeepEqual(all, map[string]rolelease.Mark{"ses_2": other}) || (err == nil) != c.standing {
				t.Errorf("the standing marks are %+v (%v), want them: %t", all, err, c.standing)
			}
		})
	}
}

func projectsWithoutAWholeList(t *testing.T, r *rig, client *bus.Client) {
	for name, set := range map[string]func(t *testing.T){
		"Dispatch never wrote a list": func(*testing.T) {},
		"the marker was deleted":      func(t *testing.T) { r.drop(t, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey) },
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, projectsStream)
			r.put(t, bus.PrivateProjectsBucket, "ACME", []byte("private"))
			set(t)
			projects := r.open(t, client).Projects
			for _, project := range []string{"ACME", "INFRA"} {
				if got := projects.Public(t.Context(), project); got != rolelease.Unknown {
					t.Errorf("without a whole list %s is read as %d", project, got)
				}
			}
		})
	}
}

// Each store changes at the moment when its reader asks for the record that names has.
func changedWhileRead(t *testing.T, r *rig) {
	for name, c := range map[string]struct {
		request, names string
		set, change    func(t *testing.T)
		check          func(t *testing.T, stores roleservice.Stores, changed func() time.Time)
	}{
		"the store's clock is not older than the records": {
			request: "$JS.API.STREAM.MSG.GET." + claimsStream, names: bus.RoleGroupRest,
			set:    func(t *testing.T) { r.empty(t, claimsStream) },
			change: func(*testing.T) {},
			check: func(t *testing.T, stores roleservice.Stores, changed func() time.Time) {
				if got, err := stores.Groups.Read(t.Context()); err != nil || got.StoreTime.Before(changed()) {
					t.Errorf("the groups are read as %+v (%v), and a record was asked for at %s", got, err, changed())
				}
			},
		},
		"a presence of a lost store is not gone": {
			request: "$JS.API.STREAM.INFO." + presenceStream, names: "ses_1.*",
			set:    func(t *testing.T) { r.seen(t, "ses_1", "p1") },
			change: func(t *testing.T) { r.lose(t, presenceStream) },
			check: func(t *testing.T, stores roleservice.Stores, changed func() time.Time) {
				if got, err := stores.Presence.Read(t.Context(), "ses_1", "p1"); err != nil || !got.Seen.IsZero() || got.Since.Before(changed()) {
					t.Errorf("the presence is read as %+v (%v), and its store was lost at %s", got, err, changed())
				}
			},
		},
		"a mark of a lost store is unknown": {
			request: "$JS.API.STREAM.MSG.GET." + marksStream, names: markKey,
			set: func(t *testing.T) {
				r.empty(t, marksStream, fanoutStream)
				r.reconciled(t, 0)
				rolestoretest.Mark(t, r.conn, "ses_1", "actor-1", 1, nil)
			},
			change: func(t *testing.T) { r.lose(t, marksStream) },
			check: func(t *testing.T, stores roleservice.Stores, _ func() time.Time) {
				if got, err := stores.Marks.Read(t.Context(), "ses_1"); err == nil {
					t.Errorf("the mark is read as %+v", got)
				}
			},
		},
		"a project of a lost list is unknown": {
			request: "$JS.API.STREAM.INFO." + projectsStream, names: ".ACME",
			set: func(t *testing.T) {
				r.empty(t, projectsStream)
				rolestoretest.Private(t, r.conn, "ACME")
			},
			change: func(t *testing.T) { r.lose(t, projectsStream) },
			check: func(t *testing.T, stores roleservice.Stores, _ func() time.Time) {
				if got := stores.Projects.Public(t.Context(), "ACME"); got != rolelease.Unknown {
					t.Errorf("the project is read as %d", got)
				}
			},
		},
		"a private project is not public while the first list is written": {
			request: "$JS.API.STREAM.INFO." + projectsStream, names: "." + bus.PrivateProjectsSyncedKey,
			set:    func(t *testing.T) { r.empty(t, projectsStream) },
			change: func(t *testing.T) { rolestoretest.Private(t, r.conn, "ACME") },
			check: func(t *testing.T, stores roleservice.Stores, _ func() time.Time) {
				if got := stores.Projects.Public(t.Context(), "ACME"); got == rolelease.Yes {
					t.Error("the private project is read as public")
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c.set(t)
			var once sync.Once
			var at time.Time
			relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), c.request, func(request []byte) ([]byte, error) {
				if strings.Contains(string(request), c.names) {
					once.Do(func() { at = time.Now(); c.change(t) })
				}
				return request, nil
			})
			changed := func() time.Time {
				once.Do(func() { t.Errorf("no request on %s named %s", c.request, c.names) })
				return at
			}
			c.check(t, r.open(t, r.client(t, relay.URL())), changed)
			changed()
		})
	}
}

func answerIsKept(t *testing.T, r *rig) {
	const asks = 200
	r.empty(t, projectsStream)
	rolestoretest.Private(t, r.conn)
	var requests atomic.Int64
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+projectsStream, func(request []byte) ([]byte, error) {
		requests.Add(1)
		return request, nil
	})
	projects := r.open(t, r.client(t, relay.URL())).Projects
	for range asks {
		if got := projects.Public(t.Context(), "ACME"); got != rolelease.Yes {
			t.Fatalf("the project is read as %d", got)
		}
	}
	if sent := requests.Load(); sent >= asks {
		t.Errorf("%d questions about one project sent %d requests", asks, sent)
	}
}

// A notice that its own stream does not take is not stored, whoever else takes it.
func noticeWithoutItsStream(t *testing.T, r *rig, notices roleservice.Notices) {
	store := func() error { return notices.Store(t.Context(), storetest.NoticeSubject, "notice.role.1", nil) }
	rolestoretest.Delete(t, r.conn, bus.Stream)
	if err := store(); err == nil {
		t.Error("a notice that no stream takes is stored")
	}
	other := nats.StreamConfig{Name: "OTHER", Subjects: []string{storetest.NoticeSubject}}
	rolestoretest.Make(t, r.cluster, r.conn, other)
	if err := store(); err == nil {
		t.Error("a notice that another stream takes is stored")
	}
	rolestoretest.Delete(t, r.conn, other.Name)
	rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[bus.Stream])
}

func openRefuses(t *testing.T, r *rig, client *bus.Client) {
	refused := func(t *testing.T, stream string) {
		t.Helper()
		_, _, err := rolestore.Open(testwait.Context(t), client, nil, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(stream, "KV_")) {
			t.Errorf("Open says %v, want an error that names %s", err, stream)
		}
	}
	for stream, config := range rolestoretest.Configs() {
		t.Run("without "+stream, func(t *testing.T) {
			rolestoretest.Delete(t, r.conn, stream)
			refused(t, stream)
			if info, err := r.js.StreamInfo(stream); err == nil {
				t.Errorf("Open made %s", info.Config.Name)
			}
			rolestoretest.Make(t, r.cluster, r.conn, config)
		})
	}
	for name, c := range map[string]struct {
		stream string
		change func(*nats.StreamConfig)
	}{
		"mail that ends by its age":     {rolestore.MailStream, func(c *nats.StreamConfig) { c.MaxAge = 72 * time.Hour }},
		"mail that makes room":          {rolestore.MailStream, func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }},
		"outcomes that never end":       {outcomesStream, func(c *nats.StreamConfig) { c.MaxAge = 0 }},
		"outcomes that end after a day": {outcomesStream, func(c *nats.StreamConfig) { c.MaxAge = 24 * time.Hour }},
	} {
		t.Run(name, func(t *testing.T) {
			config := rolestoretest.Configs()[c.stream]
			c.change(&config)
			rolestoretest.Delete(t, r.conn, c.stream)
			rolestoretest.Make(t, r.cluster, r.conn, config)
			refused(t, c.stream)
			r.lose(t, c.stream)
		})
	}
	stores := r.open(t, client)
	if want := int(client.Connection().MaxPayload()); stores.MaxAnswer != want {
		t.Errorf("an answer may have %d bytes, and the connection takes %d", stores.MaxAnswer, want)
	}
}
