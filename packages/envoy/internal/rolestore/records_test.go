package rolestore_test

import (
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// The stores hold what other programs write. These are the states in which no store of the service itself
// would leave them.
func TestRecordsOfOthers(t *testing.T) {
	r := start(t)
	client := r.client(t, r.cluster.URL())
	t.Run("groups", func(t *testing.T) { groupRecords(t, r, client) })
	t.Run("projects", func(t *testing.T) { projectsWithoutAWholeList(t, r, client) })
	t.Run("changed while it is read", func(t *testing.T) { changedWhileRead(t, r) })
	t.Run("a kept answer", func(t *testing.T) { answerIsKept(t, r) })
	t.Run("notices", func(t *testing.T) { noticeWithoutItsStream(t, r, r.open(t, client).Notices) })
	t.Run("a restored snapshot", func(t *testing.T) { restoredRecords(t, r, client) })
	t.Run("a cutoff", func(t *testing.T) { cutoffStands(t, r) })
	t.Run("open", func(t *testing.T) { openRefuses(t, r, client) })
}

func groupRecords(t *testing.T, r *rig, client *nats.Conn) {
	const (
		small = `{"v":1,"side":"service","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"roles":["ACME.reviewer"]}`
		rest  = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null}`
	)
	service, listener := roleservice.Group{Side: roleservice.SideService}, roleservice.Group{Side: roleservice.SideListener}
	inSmall := map[string]bool{"ACME.reviewer": true}
	for name, c := range map[string]struct {
		small, rest string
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
			r.empty(t, groupsStream)
			for key, value := range map[string]string{bus.RoleGroupSmall: c.small, bus.RoleGroupRest: c.rest} {
				switch value {
				case "":
				case "-":
					r.drop(t, bus.RoleGroupsBucket, key)
				default:
					r.put(t, bus.RoleGroupsBucket, key, []byte(value))
				}
			}
			got, err := r.open(t, client).Groups.Read(t.Context())
			got.StoreTime = time.Time{}
			if (err != nil) != c.fails || !reflect.DeepEqual(got, c.want) {
				t.Errorf("the records are read as %+v (%v), want %+v and an error: %t", got, err, c.want, c.fails)
			}
		})
	}
}

func projectsWithoutAWholeList(t *testing.T, r *rig, client *nats.Conn) {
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

func changedWhileRead(t *testing.T, r *rig) {
	for name, c := range map[string]struct {
		request, names string
		set, change    func(t *testing.T)
		check          func(t *testing.T, stores roleservice.Stores, changed func() time.Time)
	}{
		"the store's clock is not older than the records": {
			request: "$JS.API.STREAM.MSG.GET." + groupsStream, names: bus.RoleGroupRest,
			set:    func(t *testing.T) { r.empty(t, groupsStream) },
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
		"not every project is public while the first list is written": {
			request: "$JS.API.STREAM.INFO." + projectsStream, names: "." + bus.PrivateProjectsSyncedKey,
			set:    func(t *testing.T) { r.empty(t, projectsStream) },
			change: func(t *testing.T) { rolestoretest.Private(t, r.conn, "ACME") },
			check: func(t *testing.T, stores roleservice.Stores, _ func() time.Time) {
				if got := stores.Projects.AllPublic(t.Context()); got == rolelease.Yes {
					t.Error("every project is read as public, and one is private")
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

func restoredRecords(t *testing.T, r *rig, client *nats.Conn) {
	const deleted = "ACME.tester"
	keys := map[string]string{
		leasesStream: role, linksStream: rolelease.Link{Session: "ses_2", Replaced: "ses_1"}.Key(),
		groupsStream: bus.RoleGroupSmall, outcomesStream: "one",
	}
	open := func() map[string]roleservice.Bucket {
		stores := r.open(t, client)
		return map[string]roleservice.Bucket{
			leasesStream: stores.Leases, linksStream: stores.Links,
			groupsStream: r.bucket(t, client, bus.RoleGroupsBucket), outcomesStream: stores.Outcomes,
		}
	}
	write := func(bucket roleservice.Bucket, key, text string, over uint64) roleservice.Record {
		t.Helper()
		if landed, err := bucket.Write(t.Context(), key, storetest.Record(text), over); err != nil || !landed {
			t.Fatalf("write %s under %s: %t (%v)", text, key, landed, err)
		}
		record, err := bucket.Read(t.Context(), key)
		if err != nil || !record.Found {
			t.Fatalf("%s is read as %+v (%v)", key, record, err)
		}
		return record
	}
	r.empty(t, leasesStream, linksStream, groupsStream, outcomesStream)
	stores, before := open(), map[string]roleservice.Record{}
	gone := write(stores[leasesStream], deleted, "deleted", 0)
	for stream, bucket := range stores {
		replaced := write(bucket, keys[stream], "replaced", 0)
		before[stream] = write(bucket, keys[stream], "kept", replaced.Revision)
	}
	if landed, err := stores[leasesStream].Delete(t.Context(), deleted, gone.Revision); err != nil || !landed {
		t.Fatalf("delete %s: %t (%v)", deleted, landed, err)
	}
	for stream := range keys {
		snapshot, err := testnats.SnapshotStream(testwait.Context(t), r.conn, stream)
		if err != nil {
			t.Fatal(err)
		}
		rolestoretest.SetBack(t, r.cluster, r.conn, stream, snapshot)
	}
	for stream, bucket := range open() {
		key, want := keys[stream], before[stream]
		if got, err := bucket.Read(t.Context(), key); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the restored %s has %q at revision %d under %s (%v), want %q at %d", stream, got.Value, got.Revision, key, err, want.Value, want.Revision)
		}
		if stored, err := bucket.Keys(t.Context(), ">"); err != nil || !slices.Equal(stored, []string{key}) {
			t.Errorf("the restored %s lists %q (%v), want %s alone", stream, stored, err, key)
		}
	}
}

func cutoffStands(t *testing.T, r *rig) {
	r.empty(t, leasesStream, linksStream, groupsStream, outcomesStream)
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	registry, log := metrics.New(), &logtest.Buffer{}
	signals, logger := roleservice.NewSignals(registry), slog.New(slog.NewTextHandler(log, nil))
	stores := r.openWith(t, r.conn, signals, logger)
	record := []byte(`{"v":1}`)
	cutoffs := map[string]string{
		contracts.RoleMailboxCutoffSubject(2, contracts.CutoffSmall, 0, 1):               topology.RoleMailStream(2).Name(),
		"$KV." + bus.RoleLeasesBucket + "." + contracts.CutoffKey(contracts.CutoffSmall): leasesStream,
	}
	before := map[string]uint64{}
	for subject, stream := range cutoffs {
		stored, err := r.js.Publish(subject, record)
		if err != nil || stored.Stream != stream {
			t.Fatalf("put a cutoff under %s: %+v, %v", subject, stored, err)
		}
		before[subject] = stored.Sequence
	}
	testwait.Until(t, "the copy of the leases to hold the cutoff", func() (bool, bool) {
		all, err := stores.Held.All(t.Context())
		return true, err == nil && all[contracts.CutoffKey(contracts.CutoffSmall)] != nil
	})

	if err := roleservice.New(stores, roleservice.Options{Now: time.Now, Logger: logger, Signals: signals}).Pass(t.Context()); err != nil {
		t.Errorf("the pass was not whole: %v", err)
	}
	for subject, stream := range cutoffs {
		if left, err := r.js.GetLastMsg(stream, subject); err != nil || left.Sequence != before[subject] {
			t.Errorf("after a pass the cutoff under %s is %+v (%v), want it as it was put, at %d", subject, left, err, before[subject])
		}
	}
	for _, count := range []string{"envoy_role_service_foreign_messages_total", "envoy_role_service_unreadable_records_total", "envoy_role_service_unreadable_copies"} {
		if text := string(registry.Text(count)); !strings.Contains(text, count+" 0\n") {
			t.Errorf("the signal says %q, want that nothing was counted", text)
		}
	}
	if text := log.String(); strings.Contains(text, "cutoff") || strings.Contains(text, "level=ERROR") {
		t.Errorf("the pass wrote about a cutoff:\n%s", text)
	}
}

func openRefuses(t *testing.T, r *rig, client *nats.Conn) {
	refused := func(t *testing.T, stream, why string) {
		t.Helper()
		_, _, err := rolestore.Open(testwait.Context(t), client, client, rolestore.NewSeen(time.Now), nil, nil, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(stream, "KV_")) || !strings.Contains(err.Error(), why) {
			t.Errorf("Open says %v, want an error that names %s and says %q", err, stream, why)
		}
	}
	for stream, config := range rolestoretest.Configs() {
		t.Run("without "+stream, func(t *testing.T) {
			rolestoretest.Delete(t, r.conn, stream)
			refused(t, stream, "")
			if info, err := r.js.StreamInfo(stream); err == nil {
				t.Errorf("Open made %s", info.Config.Name)
			}
			rolestoretest.Make(t, r.cluster, r.conn, config)
		})
	}
	mail := topology.RoleMailStream(2).Name()
	for name, c := range map[string]struct {
		stream, why string
		change      func(*nats.StreamConfig)
	}{
		"mail of another number of streams": {mail, topology.RoleMailCountMetadataKey, func(c *nats.StreamConfig) {
			c.Metadata = maps.Clone(c.Metadata)
			c.Metadata[topology.RoleMailCountMetadataKey] = "8"
		}},
		"mail of a stream that takes itself for another": {mail, topology.RoleMailNumberMetadataKey, func(c *nats.StreamConfig) {
			c.Metadata = topology.RoleMailStream(0).Metadata()
		}},
		"mail of some projects alone": {mail, "takes", func(c *nats.StreamConfig) {
			c.Subjects = []string{topology.RoleMailStream(2).Prefix() + "ACME.>"}
		}},
		"mail that ends by its age": {mail, "after 72h", func(c *nats.StreamConfig) { c.MaxAge = 72 * time.Hour }},
		"mail that makes room": {mail, "to make room", func(c *nats.StreamConfig) {
			c.Discard, c.DiscardNewPerSubject = nats.DiscardOld, false
		}},
		"mail that is stored elsewhere": {mail, "subject_transform", func(c *nats.StreamConfig) {
			c.SubjectTransform = &nats.SubjectTransformConfig{Source: c.Subjects[0], Destination: "elsewhere.>"}
		}},
		"mail with two copies on a subject":   {mail, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"mail that a newer copy replaces":     {mail, "discard_new_per_subject", func(c *nats.StreamConfig) { c.DiscardNewPerSubject = false }},
		"mail that can be rolled up":          {mail, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
		"mail that nobody can end":            {mail, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"mail that stays only for a consumer": {mail, "retention", func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }},
		"mail that can end by itself":         {mail, "allow_msg_ttl", func(c *nats.StreamConfig) { c.AllowMsgTTL = true }},
		"outcomes that never end":             {outcomesStream, "for 0s", func(c *nats.StreamConfig) { c.MaxAge = 0 }},
		"outcomes that end after a day":       {outcomesStream, "for 24h", func(c *nats.StreamConfig) { c.MaxAge = 24 * time.Hour }},
		"leases that keep two values":         {leasesStream, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"leases that nobody can delete":       {leasesStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"links that nobody can delete":        {linksStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"groups that nobody can delete":       {groupsStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"links that can end by themselves":    {linksStream, "allow_msg_ttl", func(c *nats.StreamConfig) { c.AllowMsgTTL = true }},
		"groups that a roll-up empties":       {groupsStream, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
		"outcomes that a roll-up empties":     {outcomesStream, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
	} {
		t.Run(name, func(t *testing.T) {
			config := rolestoretest.Configs()[c.stream]
			c.change(&config)
			rolestoretest.Delete(t, r.conn, c.stream)
			rolestoretest.Make(t, r.cluster, r.conn, config)
			refused(t, c.stream, c.why)
			r.lose(t, c.stream)
		})
	}
	t.Run("mail without an identity", func(t *testing.T) {
		info, err := r.js.StreamInfo(mail)
		if err != nil {
			t.Fatal(err)
		}
		delete(info.Config.Metadata, bus.StreamIDMetadataKey)
		testnats.UpdateStream(t, r.js, info.Config)
		refused(t, mail, bus.StreamIDMetadataKey)
		r.lose(t, mail)
	})
	stores := r.open(t, client)
	if want := int(client.MaxPayload()); stores.MaxAnswer != want {
		t.Errorf("an answer may have %d bytes, and the connection takes %d", stores.MaxAnswer, want)
	}
}
