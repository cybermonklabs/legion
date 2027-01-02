package rolestore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	t.Run("the private projects alone", func(t *testing.T) { privateAlone(t, r) })
	t.Run("a list without its mark", func(t *testing.T) { projectsWithoutTheirMark(t, r) })
	t.Run("a list of several pages", func(t *testing.T) { projectsOfEachPage(t, r) })
	t.Run("a project that nobody can judge", func(t *testing.T) { projectThatNobodyCanJudge(t, r) })
	t.Run("the requests for the projects", func(t *testing.T) { requestsForTheProjects(t, r) })
	t.Run("a list that counts less than its stream", func(t *testing.T) { listOfAPart(t, r) })
	t.Run("a private project behind an empty answer", func(t *testing.T) { privateBehindAnEmptyAnswer(t, r) })
	t.Run("changed while it is read", func(t *testing.T) { changedWhileRead(t, r) })
	t.Run("a list written again while it is read", func(t *testing.T) { listWrittenAgain(t, r) })
	t.Run("a kept answer", func(t *testing.T) { answerIsKept(t, r) })
	t.Run("notices", func(t *testing.T) { noticeWithoutItsStream(t, r, r.open(t, client).Notices) })
	t.Run("a cutoff", func(t *testing.T) { cutoffStands(t, r) })
	t.Run("the number of a cutoff", func(t *testing.T) { cutoffIsRead(t, r) })
	t.Run("open", func(t *testing.T) { openRefuses(t, r, client) })
	t.Run("a stream that is away", func(t *testing.T) { refusalWritesItsLine(t, r) })
}

func privateAlone(t *testing.T, r *rig) {
	r.empty(t, projectsStream)
	client := r.client(t, r.cluster.URL())
	private, err := rolestore.PrivateOn(t.Context(), client, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if list, err := private(t.Context()); err == nil {
		t.Errorf("without a list the private projects are %v", list)
	}
	rolestoretest.Private(t, r.conn, "ACME", "CORE", "OPEN")
	rolestoretest.Private(t, r.conn, "ACME", "CORE")
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishMsg(&nats.Msg{Subject: "$KV." + bus.PrivateProjectsBucket + ".CORE", Header: nats.Header{"KV-Operation": {"DEL"}, nats.JSStream: {"OTHER"}}}); err != nil {
		t.Fatal(err)
	}
	list, err := private(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	judged := r.open(t, client).Projects
	for project, want := range map[string]rolelease.Answer{"ACME": rolelease.No, "CORE": rolelease.No, "OPEN": rolelease.Yes, "INFRA": rolelease.Yes} {
		if got := judged.Public(t.Context(), project); got != want || slices.Contains(list, project) != (want == rolelease.No) {
			t.Errorf("%s is judged as %d with the private projects %v, want %d and that it is listed: %t", project, got, list, want, want == rolelease.No)
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if list, err := private(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("once its time is over a reading gives %v (%v)", list, err)
	}
	client.Close()
	if list, err := private(t.Context()); err == nil {
		t.Errorf("without a connection the private projects are %v", list)
	}
}

func (r *rig) listsAnswered(t *testing.T, bucket string, swap func(request []byte) []byte) (roleservice.Stores, *atomic.Int64) {
	t.Helper()
	var left atomic.Int64
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO.KV_"+bucket, func(request []byte) ([]byte, error) {
		if other := swap(request); !bytes.Equal(other, request) && left.Add(-1) >= 0 {
			return other, nil
		}
		return request, nil
	})
	return r.open(t, r.client(t, relay.URL())), &left
}

func listOfAPart(t *testing.T, r *rig) {
	r.put(t, bus.RoleLeasesBucket, "PART.one", []byte(`{"v":1}`))
	r.put(t, bus.RoleLeasesBucket, "PART.two", []byte(`{"v":1}`))
	r.seen(t, "ses_part_one", "p")
	r.seen(t, "ses_part_two", "p")
	for name, row := range map[string]struct {
		bucket, one string
		read        func(stores roleservice.Stores) (int, error)
	}{
		"each key": {bus.RoleLeasesBucket, "PART.one", func(s roleservice.Stores) (int, error) {
			got, err := s.Leases.Keys(testwait.Context(t), ">")
			return len(got), err
		}},
		"each lease": {bus.RoleLeasesBucket, "PART.one", func(s roleservice.Stores) (int, error) {
			got, err := s.Held.All(testwait.Context(t))
			return len(got), err
		}},
		"each process": {native.PresenceBucket, presenceKey(t, "ses_part_one", "p"), func(s roleservice.Stores) (int, error) {
			got, err := s.Presence.Known(testwait.Context(t))
			return len(got), err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			stores, left := r.listsAnswered(t, row.bucket, func(request []byte) []byte {
				return bytes.Replace(request, []byte(row.bucket+`.\u003e`), []byte(row.bucket+"."+row.one), 1)
			})
			var whole int
			testwait.Until(t, "the list to have both entries", func() (error, bool) {
				entries, err := row.read(stores)
				whole = entries
				return err, err == nil && entries >= 2
			})
			for others, fails := range map[int64]error{1: nil, 2: bus.ErrOtherAnswer} {
				left.Store(others)
				got, err := row.read(stores)
				if !errors.Is(err, fails) || err == nil && got != whole || left.Load() > 0 {
					t.Errorf("after %d answers for one key the list has %d entries, %v; want %d, or %v", others, got, err, whole, fails)
				}
			}
		})
	}
}

func privateBehindAnEmptyAnswer(t *testing.T, r *rig) {
	r.put(t, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, rolestoretest.Synced())
	r.put(t, bus.PrivateProjectsBucket, "HIDDEN", []byte("1"))
	stores, left := r.listsAnswered(t, bus.PrivateProjectsBucket, func(request []byte) []byte {
		return bytes.Replace(request, []byte(`.HIDDEN"`), []byte(`.NOBODY"`), 1)
	})
	left.Store(1)
	if got := stores.Projects.Public(testwait.Context(t), "HIDDEN"); got != rolelease.No || left.Load() > 0 {
		t.Errorf("a private project whose first answer is empty is public: %v, want %v", got, rolelease.No)
	}
}

func refusalWritesItsLine(t *testing.T, r *rig) {
	rolestoretest.Delete(t, r.conn, bus.Stream)
	lines := eventlinetest.Install(t, eventline.RoleService, "stores", time.Hour)
	_, end, err := rolestore.Open(testwait.Context(t), r.client(t, r.cluster.URL()), r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
	if err == nil {
		end()
		t.Fatal("the stores open without the stream of the notices")
	}
	want := []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "streamInfo", Code: 10059}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("the refused question wrote the lines %+v, want %+v (%v)", got, want, err)
	}
}

func groupRecords(t *testing.T, r *rig, client *nats.Conn) {
	const (
		small = `{"v":1,"side":"service","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":5,"roles":["ACME.reviewer"]}`
		rest  = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":5}`
	)
	service, listener := roleservice.Group{Side: roleservice.SideService, Number: 5}, roleservice.Group{Side: roleservice.SideListener, Number: 5}
	inSmall := map[string]bool{"ACME.reviewer": true}
	for name, c := range map[string]struct {
		small, rest string
		want        roleservice.Groups
		fails       bool
	}{
		"both are there":                        {small: small, rest: rest, want: roleservice.Groups{Small: service, Rest: listener, InSmall: inSmall}},
		"the rest has none":                     {small: small, want: roleservice.Groups{Small: service, InSmall: inSmall}},
		"the rest was deleted":                  {small: small, rest: "-", fails: true},
		"the small group has none":              {rest: rest},
		"the small group was deleted":           {small: "-", rest: rest, fails: true},
		"a later release wrote the small group": {small: `{"v":3}`, rest: rest},
		"a later release wrote the rest":        {small: small, rest: `{"v":3,"side":"service"}`, want: roleservice.Groups{Small: service, InSmall: inSmall}},
		"the small group is unreadable":         {small: rest, rest: rest, fails: true},
		"the rest is unreadable":                {small: small, rest: small, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			r.empty(t, groupsStream, copyStream)
			for key, value := range map[string]string{bus.RoleGroupSmall: c.small, bus.RoleGroupRest: c.rest} {
				for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
					switch value {
					case "":
					case "-":
						r.drop(t, bucket, key)
					default:
						r.put(t, bucket, key, []byte(value))
					}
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
	marker := func(value string) func(t *testing.T) {
		return func(t *testing.T) {
			r.put(t, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(value))
		}
	}
	for name, set := range map[string]func(t *testing.T){
		"Dispatch never wrote a list":  func(*testing.T) {},
		"the marker was deleted":       func(t *testing.T) { r.drop(t, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey) },
		"the marker has another text":  marker("private"),
		"the marker is an empty value": marker(""),

		"the marker is a time in another zone": marker("2026-12-31T16:05:09.12345678+02:00"),
		"the marker's fraction ends in a zero": marker("2026-12-31T14:05:09.123456780Z"),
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
			if private, err := projects.Private(t.Context()); err == nil {
				t.Errorf("a list that is not whole is given as %v", private)
			}
		})
	}
}

func projectsWithoutTheirMark(t *testing.T, r *rig) {
	r.empty(t, projectsStream)
	rolestoretest.Private(t, r.conn, "ACME", "CORE")
	const every, prefix = "$KV." + bus.PrivateProjectsBucket + ".>", "$KV." + bus.PrivateProjectsBucket + "."
	var only atomic.Pointer[string]
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+projectsStream, func(request []byte) ([]byte, error) {
		var ask map[string]any
		if key := only.Load(); key == nil || json.Unmarshal(request, &ask) != nil || ask["subjects_filter"] != every {
			return request, nil
		}
		ask["subjects_filter"] = prefix + *only.Load()
		return json.Marshal(ask)
	})
	projects := r.open(t, r.client(t, relay.URL())).Projects
	private, err := projects.Private(t.Context())
	if slices.Sort(private); err != nil || !slices.Equal(private, []string{"ACME", "CORE"}) {
		t.Fatalf("the private projects are read as %v (%v)", private, err)
	}
	for what, key := range map[string]string{"a list with a project alone": "ACME", "a list with nothing": "NOBODY", "a list with its mark alone": bus.PrivateProjectsSyncedKey} {
		only.Store(&key)
		if private, err := projects.Private(t.Context()); err == nil {
			t.Errorf("%s, while the stream holds two projects and the mark, is given as %v", what, private)
		}
	}
	only.Store(nil)
	if private, err := projects.Private(t.Context()); err != nil || len(private) != 2 {
		t.Errorf("the whole list is read as %v (%v) again", private, err)
	}

	_, url := testnats.Start(t)
	elsewhere := testnats.Connect(t, url)
	t.Cleanup(elsewhere.Close)
	other := rolestoretest.Configs()[projectsStream]
	other.Replicas = 1
	js, err := elsewhere.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&other); err != nil {
		t.Fatal(err)
	}
	rolestoretest.Put(t, elsewhere, bus.PrivateProjectsBucket, "ACME", []byte("private"))
	if private, err := r.listedBy(t, elsewhere, func(answer []byte, _ int) []byte { return answer }).Private(t.Context()); err == nil {
		t.Errorf("a whole list of another stream, which has no mark, is given as %v", private)
	}
	rolestoretest.Private(t, elsewhere, "ACME", "OTHER")
	if private, err := r.listedBy(t, elsewhere, func(answer []byte, _ int) []byte { return answer }).Private(t.Context()); err == nil {
		t.Errorf("a whole list of another stream, with a project that the stream does not hold, is given as %v", private)
	}
}

func (r *rig) listedBy(t *testing.T, conn *nats.Conn, answer func(whole []byte, offset int) []byte) roleservice.Projects {
	t.Helper()
	asked := "lists." + nats.NewInbox()
	if _, err := r.conn.Subscribe(asked, func(request *nats.Msg) {
		var ask struct {
			Filter string `json:"subjects_filter"`
			Offset int    `json:"offset"`
		}
		if err := json.Unmarshal(request.Data, &ask); err != nil {
			t.Errorf("read the request for a list: %v", err)
			return
		}
		whole, err := conn.Request("$JS.API.STREAM.INFO."+projectsStream, []byte(`{"subjects_filter":"`+ask.Filter+`"}`), 5*time.Second)
		if err != nil {
			t.Errorf("read the list: %v", err)
			return
		}
		_ = request.Respond(answer(whole.Data, ask.Offset))
	}); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitInterest(t, asked)
	relay := testnats.StartUnansweredSubjectInfoRelayOn(t, r.cluster.Servers[0].URL(), projectsStream, "$KV."+bus.PrivateProjectsBucket+".>")
	relay.Misdirect(0, math.MaxInt, asked)
	return r.open(t, askedByAnybody(t, relay.URL())).Projects
}

func projectsOfEachPage(t *testing.T, r *rig) {
	r.empty(t, projectsStream)
	want := []string{"ACME", "CORE", "INFRA", "OPS"}
	rolestoretest.Private(t, r.conn, want...)
	const page = 2
	private, err := r.listedBy(t, r.conn, func(whole []byte, offset int) []byte {
		var answer map[string]any
		if err := json.Unmarshal(whole, &answer); err != nil {
			t.Errorf("read the whole list: %v", err)
			return nil
		}
		state := answer["state"].(map[string]any)
		subjects := state["subjects"].(map[string]any)
		listed := slices.Sorted(maps.Keys(subjects))
		for i, subject := range listed {
			if i < offset || i >= offset+page {
				delete(subjects, subject)
			}
		}
		cut, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("write a page of the list: %v", err)
		}
		return cut
	}).Private(t.Context())
	if slices.Sort(private); err != nil || !slices.Equal(private, want) {
		t.Errorf("the private projects of a list in pages of %d are read as %v (%v), want %v", page, private, err, want)
	}
}

func projectThatNobodyCanJudge(t *testing.T, r *rig) {
	r.empty(t, projectsStream)
	rolestoretest.Private(t, r.conn, "ACME", "CORE")
	unread := bustest.StartUnreadableKeys(t, r.cluster.Servers[0].URL(), bus.PrivateProjectsBucket)
	unread.FailWhere(func(read bustest.StoredRead) bool {
		return read.Kind == bustest.LastRead && read.Subject == "$KV."+bus.PrivateProjectsBucket+".CORE"
	})
	projects := r.open(t, r.client(t, unread.URL())).Projects
	if private, err := projects.Private(t.Context()); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("while nobody can judge one project the list is %v (%v), want %v", private, err, bus.ErrUnreadableSubject)
	}
	unread.Heal()
	if private, err := projects.Private(t.Context()); err != nil || len(private) != 2 {
		t.Errorf("once each project can be judged the list is %v (%v), want both", private, err)
	}
}

func requestsForTheProjects(t *testing.T, r *rig) {
	const again = 20
	want := []string{"ACME", "CORE", "INFRA"}
	r.empty(t, projectsStream)
	rolestoretest.Private(t, r.conn, append([]string{"OPEN", "PUBLIC"}, want...)...)
	rolestoretest.Private(t, r.conn, want...)
	const names = 5
	client := r.client(t, r.cluster.Servers[0].URL())
	projects := r.open(t, client).Projects
	beside := testnats.Connect(t, client.ConnectedUrl())
	t.Cleanup(beside.Close)
	var asked []*nats.Subscription
	for _, api := range []string{"$JS.API.STREAM.INFO.", "$JS.API.STREAM.MSG.GET."} {
		sub, err := beside.SubscribeSync(api + projectsStream)
		if err != nil {
			t.Fatal(err)
		}
		asked = append(asked, sub)
	}
	flush := func(conn *nats.Conn) {
		t.Helper()
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	requests := func() (sent int) {
		t.Helper()
		flush(client)
		flush(beside)
		for _, sub := range asked {
			n, _, err := sub.Pending()
			if err != nil {
				t.Fatal(err)
			}
			sent += n
		}
		return sent
	}
	flush(beside)
	private, err := projects.Private(t.Context())
	if slices.Sort(private); err != nil || !slices.Equal(private, want) {
		t.Errorf("the private projects are read as %v (%v), want %v and none that is public again", private, err, want)
	}
	first := requests()
	if first != 3+names {
		t.Errorf("the first list of %d names took %d requests, want %d", names, first, 3+names)
	}
	for range again {
		if _, err := projects.Private(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if more := requests() - first; more >= again*(3+names) {
		t.Errorf("%d more lists took %d requests, want fewer than %d", again, more, again*(3+names))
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
			set:    func(t *testing.T) { r.empty(t, groupsStream, copyStream) },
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

func listWrittenAgain(t *testing.T, r *rig) {
	r.empty(t, projectsStream)
	rolestoretest.Private(t, r.conn, "ACME")
	var gone, again atomic.Bool
	relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.>", func(request []byte) ([]byte, error) {
		switch asked := string(request); {
		case strings.Contains(asked, ".ACME") && gone.CompareAndSwap(false, true):
			r.empty(t, projectsStream)
		case strings.Contains(asked, "."+bus.PrivateProjectsSyncedKey) && gone.Load() && again.CompareAndSwap(false, true):
			rolestoretest.Private(t, r.conn, "ACME")
		}
		return request, nil
	})
	if got := r.open(t, r.client(t, relay.URL())).Projects.Public(t.Context(), "ACME"); got != rolelease.Unknown {
		t.Errorf("a private project whose list was written again meanwhile is read as %d", got)
	}
	if !again.Load() {
		t.Error("the list was not written again while the project was read")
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

func openRefuses(t *testing.T, r *rig, client *nats.Conn) {
	refused := func(t *testing.T, stream, why string) {
		t.Helper()
		_, _, err := rolestore.Open(testwait.Context(t), client, r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(stream, "KV_")) || !strings.Contains(err.Error(), why) {
			t.Errorf("Open says %v, want an error that names %s and says %q", err, stream, why)
		}
		stores, _, err := rolestore.OpenLog(testwait.Context(t), client, r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
		if err == nil {
			_, _, err = rolestore.OpenNative(testwait.Context(t), stores, client, r.calls, rolestore.NewSeen(time.Now), nil, slog.New(slog.DiscardHandler))
		}
		set, unnamed := topology.ServersOf(stream)
		if unnamed != nil {
			t.Fatal(unnamed)
		}
		where := map[topology.ServerSet]string{topology.LogServers: "the servers of the log: ", topology.NativeServers: "the native servers: "}[set]
		if err == nil || !strings.Contains(err.Error(), where) || set == topology.NativeServers && !rolestore.Unfit(err) {
			t.Errorf("for %s OpenLog or OpenNative says %v, want an error that names %q, and a definite one for a store on the native servers", stream, err, where)
		}
	}
	for stream, config := range rolestoretest.Configs() {
		if stream == groupsStream || stream == copyStream {
			continue
		}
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
		"mail that is stored elsewhere": {mail, "subject_transform", func(c *nats.StreamConfig) {
			c.SubjectTransform = &nats.SubjectTransformConfig{Source: c.Subjects[0], Destination: "elsewhere.>"}
		}},
		"mail that stays only for a consumer": {mail, "retention", func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }},
		"mail that can end by itself":         {mail, "allow_msg_ttl", func(c *nats.StreamConfig) { c.AllowMsgTTL = true }},
		"mail that ends by its age":           {mail, "after 72h", func(c *nats.StreamConfig) { c.MaxAge = 72 * time.Hour }},
		"mail that makes room": {mail, "to make room", func(c *nats.StreamConfig) {
			c.Discard, c.DiscardNewPerSubject = nats.DiscardOld, false
		}},
		"mail with two copies on a subject":        {mail, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"mail that a newer copy replaces":          {mail, "discard_new_per_subject", func(c *nats.StreamConfig) { c.DiscardNewPerSubject = false }},
		"mail that can be rolled up":               {mail, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
		"mail that nobody can end":                 {mail, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"outcomes that never end":                  {outcomesStream, "for 0s", func(c *nats.StreamConfig) { c.MaxAge = 0 }},
		"outcomes that end after a day":            {outcomesStream, "for 24h", func(c *nats.StreamConfig) { c.MaxAge = 24 * time.Hour }},
		"leases that keep two values":              {leasesStream, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"leases that nobody can delete":            {leasesStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"links that nobody can delete":             {linksStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"groups that nobody can delete":            {groupsStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"copied groups that nobody can delete":     {copyStream, "deny_purge", func(c *nats.StreamConfig) { c.DenyPurge = true }},
		"groups that keep two values":              {groupsStream, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"copied groups that keep two values":       {copyStream, "max_msgs_per_subject", func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }},
		"copied groups that can end by themselves": {copyStream, "allow_msg_ttl", func(c *nats.StreamConfig) { c.AllowMsgTTL = true }},
		"copied groups that a roll-up empties":     {copyStream, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
		"groups that are not written yet": {groupsStream, "has no records of the groups yet", func(c *nats.StreamConfig) {
			c.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
		}},
		"leases that end by their age":     {leasesStream, "max_age", func(c *nats.StreamConfig) { c.MaxAge = 72 * time.Hour }},
		"leases that make room":            {leasesStream, "to make room", func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }},
		"outcomes that make room":          {outcomesStream, "to make room", func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }},
		"links that can end by themselves": {linksStream, "allow_msg_ttl", func(c *nats.StreamConfig) { c.AllowMsgTTL = true }},
		"groups that a roll-up empties":    {groupsStream, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
		"outcomes that a roll-up empties":  {outcomesStream, "allow_rollup_hdrs", func(c *nats.StreamConfig) { c.AllowRollup = true }},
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
