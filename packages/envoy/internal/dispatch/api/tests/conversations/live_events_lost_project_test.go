//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	bob   = "bob@example.com"
	carol = "carol@example.com"
)

type feedPage struct {
	client  *testserver.SocketClient
	rig     *lostProjectRig
	cursor  int64
	frames  [][]byte
	events  []apitest.FeedEvent
	ends    int
	rereads int
}

func (page *feedPage) subscribe(t *testing.T, since *int64) {
	t.Helper()
	testserver.SendEventsSubscribe(t, page.client, "events", since)
	if since != nil {
		page.cursor = *since
	}
	page.step(t)
}

func (page *feedPage) step(t *testing.T) {
	t.Helper()
	arrived := horizontest.WaitInProcess(t, "the next frame of the page", page.client.Arrival(), page.rig.Database)
	if arrived.Ended {
		t.Fatalf("the page's socket ended: %v", arrived.Err)
	}
	page.frames = append(page.frames, arrived.Data)
	switch frame := testserver.DecodeSocketFrame(t, arrived.Data).(type) {
	case apiaccess.LiveEventsStart:
		if !frame.ReplayComplete {
			page.rereads++
		}
		if page.cursor == 0 {
			since, err := strconv.ParseInt(frame.Since, 10, 64)
			if err != nil {
				t.Fatalf("%q is no event id: %v", frame.Since, err)
			}
			page.cursor = since
		}
	case core.LiveEventFrame:
		var event apitest.FeedEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode the event of %+v: %v", frame, err)
		}
		page.events = append(page.events, event)
		page.cursor = event.ID
	case apiaccess.LiveEnded:
		if frame.Reason != apiaccess.LiveEndedBehindForTest {
			t.Fatalf("the subscription ended as %q, want %q", frame.Reason, apiaccess.LiveEndedBehindForTest)
		}
		page.ends++
		page.subscribe(t, &page.cursor)
	default:
		t.Fatalf("unexpected frame of the events feed: %+v", frame)
	}
}

func (page *feedPage) through(t *testing.T, last int64) []int64 {
	t.Helper()
	for page.cursor < last {
		page.step(t)
	}
	ids := make([]int64, len(page.events))
	for index, event := range page.events {
		ids[index] = event.ID
	}
	return ids
}

func (page *feedPage) forget() {
	page.frames, page.events, page.ends, page.rereads = nil, nil, 0, 0
}

func (page *feedPage) names(project string) bool {
	return slices.ContainsFunc(page.frames, func(frame []byte) bool { return bytes.Contains(frame, []byte(project)) })
}

func (rig *lostProjectRig) open(t *testing.T, login string) *feedPage {
	t.Helper()
	return &feedPage{client: rig.DialBuild(t, "dev", apitest.AsUser(login)), rig: rig}
}

type lostProjectRig struct {
	*testserver.LiveSocketRig
	fake          *clocktest.Fake
	public, vault string
}

func newLostProjectRig(t *testing.T, noticeLost bool) *lostProjectRig {
	t.Helper()
	return newLostProjectRigOn(t, storetest.Open(t), noticeLost, testserver.TestServerOptions{}, nil)
}

func newLostProjectRigOn(t *testing.T, database *store.Store, noticeLost bool, options testserver.TestServerOptions, listen func(net.Listener) net.Listener) *lostProjectRig {
	t.Helper()
	apitest.SeedPeople(t, database, "alice", bob, carol)
	fake := clocktest.New(time.Now())
	options.Store, options.SocketAccessClock = database, fake
	options.LiveSocketPingClock, options.LiveSocketClock = clocktest.Held(), clocktest.Held()
	notices := apitest.NewNoticeHub(database)
	if !noticeLost {
		options.Notices = notices.Hub
	}
	rig := &lostProjectRig{fake: fake, LiveSocketRig: testserver.NewLiveSocketRig(t, options, listen)}
	if !noticeLost {
		notices.Run(t)
	}
	api.ServerBackgroundForTest(rig.Served).StartSocketAccessRefresh()
	rig.public, rig.vault = testserver.CreatePlainIssue(t, rig.Handler, "OPEN"), testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	return rig
}

func (rig *lostProjectRig) holdRelay(t *testing.T) (hold, resume func()) {
	t.Helper()
	var held atomic.Bool
	resumed := make(chan struct{})
	resume = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(resume)
	(*api.ServerEventRelayForTest(rig.Served)).AroundPageForTest(func() func() {
		if held.Load() {
			<-resumed
		}
		return nil
	})
	return func() { held.Store(true) }, resume
}

func (rig *lostProjectRig) broker() *events.Broker { return api.ServerDepsForTest(rig.Served).Events }

func (rig *lostProjectRig) passAccessRefresh(t *testing.T) {
	t.Helper()
	due := rig.fake.Now().Add(apiaccess.SocketAccessRefreshIntervalForTest)
	rig.fake.AwaitArmedAt(t, "the check of open sockets' access", due)
	readers := api.ServerSocketAccessForTest(rig.Served).Epoch()
	rig.fake.Set(due)
	testwait.Receive(t, "the end of the readers from before the check", readers)
	rig.fake.AwaitArmedAt(t, "the check after this one", due.Add(apiaccess.SocketAccessRefreshIntervalForTest))
}

func (rig *lostProjectRig) write(t *testing.T, what string, change func(tx pgx.Tx, broker *events.Broker, by model.Actor) error) {
	t.Helper()
	apitest.AccessWrite(t, rig.Database, what, func(tx pgx.Tx) error {
		return change(tx, rig.broker(), model.Actor{Kind: "user", ID: "alice"})
	})
}

func (rig *lostProjectRig) setVisibility(t *testing.T, project, visibility string) {
	t.Helper()
	rig.write(t, "make "+project+" "+visibility, func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.SetVisibility(t.Context(), tx, broker, project, visibility, by)
		return err
	})
}

func (rig *lostProjectRig) hideVault(t *testing.T) {
	t.Helper()
	rig.setVisibility(t, "VAULT", model.ProjectPrivate)
}

func (rig *lostProjectRig) list(t *testing.T, kind, principal string) {
	t.Helper()
	rig.write(t, "list "+principal+" on VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
		return err
	})
}

func (rig *lostProjectRig) unlist(t *testing.T, kind, principal string) {
	t.Helper()
	rig.write(t, "take "+principal+" off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
		return err
	})
}

func (rig *lostProjectRig) setMemberKind(t *testing.T, login string, kind model.MemberKind) {
	t.Helper()
	rig.write(t, "make "+login+" a member of the kind "+string(kind), func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
		_, err := access.SetMemberKind(t.Context(), tx, login, kind)
		return err
	})
}

func (rig *lostProjectRig) storeEvent(t *testing.T, project, kind, payload string) int64 {
	t.Helper()
	var id int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into events (project_key, seq, type, actor, payload, notify)
		values ($1, 1000, $2, '{"kind": "user", "id": "alice"}', $3::text::jsonb, false) returning id
	`, project, kind, payload).Scan(&id); err != nil {
		t.Fatalf("store a %s of %s: %v", kind, project, err)
	}
	return id
}

func warnsOfEvent(logs *logtest.Recorder, message string, id int64, kind string) bool {
	return slices.ContainsFunc(logs.Records(), func(record slog.Record) bool {
		fields := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.Any(); return true })
		return record.Level == slog.LevelWarn && record.Message == message && fields["event_id"] == id && fields["event_type"] == kind && fields["error"] != nil
	})
}

func TestALostProjectTellsThePageToReadAgain(t *testing.T) {
	t.Parallel()
	crew := func(members ...string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "write the group crew", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.PutGroup(t.Context(), tx, broker, "crew", "alice", members, by)
				return err
			})
		}
	}
	listed := func(kind, principal string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) { rig.list(t, kind, principal) }
	}
	unlisted := func(kind, principal string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) { rig.unlist(t, kind, principal) }
	}
	owner := func(login string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "give VAULT to "+login, func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.SetOwner(t.Context(), tx, broker, "VAULT", login, by)
				return err
			})
		}
	}
	hidden := func(t *testing.T, rig *lostProjectRig) { rig.hideVault(t) }
	limited := func(t *testing.T, rig *lostProjectRig) { rig.setMemberKind(t, bob, model.MemberRestricted) }
	for _, tc := range []struct {
		name     string
		seen     []func(*testing.T, *lostProjectRig)
		lost     func(*testing.T, *lostProjectRig)
		group    bool
		everyone bool
		names    bool
	}{
		{name: "a person taken off the list", seen: []func(*testing.T, *lostProjectRig){hidden, listed(access.PrincipalPerson, bob)},
			lost: unlisted(access.PrincipalPerson, bob), names: true},
		{name: "a group taken off the list", seen: []func(*testing.T, *lostProjectRig){hidden, crew(bob), listed(access.PrincipalGroup, "crew")},
			lost: unlisted(access.PrincipalGroup, "crew"), names: true},
		{name: "a member taken out of the group", seen: []func(*testing.T, *lostProjectRig){hidden, crew(bob), listed(access.PrincipalGroup, "crew")},
			lost: crew(), group: true},
		{name: "the group deleted", seen: []func(*testing.T, *lostProjectRig){hidden, crew(bob), listed(access.PrincipalGroup, "crew")},
			lost: func(t *testing.T, rig *lostProjectRig) {
				rig.write(t, "delete the group crew", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
					_, err := access.DeleteGroup(t.Context(), tx, broker, "crew", by)
					return err
				})
			}, group: true, names: true},
		{name: "a new owner", seen: []func(*testing.T, *lostProjectRig){owner(bob), hidden}, lost: owner("alice"), names: true},
		{name: "the project made private", lost: hidden, everyone: true, names: true},
		{name: "the person made a limited member", lost: limited},
	} {
		prepared := func(t *testing.T, noticeLost bool) *lostProjectRig {
			t.Helper()
			rig := newLostProjectRig(t, noticeLost)
			testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), bob, "full", "OPEN")
			testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), carol, "full", "OPEN")
			for _, prepare := range tc.seen {
				prepare(t, rig)
			}
			return rig
		}
		for name, noticeLost := range map[string]bool{"while the page is open": false, "found by the check alone": true} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rig := prepared(t, noticeLost)
				hold, resume := rig.holdRelay(t)
				reader, other, keeps := rig.open(t, bob), rig.open(t, carol), rig.open(t, "alice")
				first := apitest.EventHead(t, rig.Database)
				for _, page := range []*feedPage{reader, other, keeps} {
					page.subscribe(t, nil)
				}
				before := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				for _, page := range []*feedPage{reader, other, keeps} {
					if got := page.through(t, before); !slices.Equal(got, []int64{before}) {
						t.Fatalf("a page got the events %v after %d, want %d", got, first, before)
					}
					page.forget()
				}
				hold()
				tc.lost(t, rig)
				if noticeLost {
					rig.passAccessRefresh(t)
				}
				reader.step(t)
				if reader.ends != 1 || reader.rereads != 1 {
					t.Fatalf("with no event to read, bob's subscription ended %d times and told the page %d times to read again, want once each",
						reader.ends, reader.rereads)
				}
				resume()
				last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				reader.through(t, last)
				other.through(t, last)
				keeps.through(t, last)
				lost := map[bool]int{true: 1}
				for login, page := range map[string]*feedPage{bob: reader, carol: other, "alice": keeps} {
					if want := lost[login == bob || login == carol && tc.everyone]; page.ends != want || page.rereads != want {
						t.Errorf("%s's subscription ended %d times and told the page %d times to read again, want %d of each",
							login, page.ends, page.rereads, want)
					}
					if login != "alice" && page.names("VAULT") {
						t.Errorf("a frame that %s got after the loss names VAULT: %s", login, page.frames)
					}
				}
			})
		}
		t.Run(tc.name+"/while the page is away", func(t *testing.T) {
			t.Parallel()
			rig := prepared(t, false)
			since := apitest.EventHead(t, rig.Database)
			tc.lost(t, rig)
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			for login, readsAgain := range map[string]bool{bob: true, carol: tc.group || tc.everyone, "alice": tc.group} {
				page := rig.open(t, login)
				page.subscribe(t, &since)
				page.through(t, last)
				if page.ends != 0 || page.rereads != map[bool]int{true: 1}[readsAgain] {
					t.Errorf("%s's subscription ended %d times and told the page %d times to read again, want no end and to read again: %t",
						login, page.ends, page.rereads, readsAgain)
				}
				if named := tc.names && login == "alice"; page.names("VAULT") != named {
					t.Errorf("a frame that %s got names VAULT: %t, want %t: %s", login, !named, named, page.frames)
				}
			}
		})
	}
	hiddenLater := func(t *testing.T, rig *lostProjectRig) { rig.setVisibility(t, "LATER", model.ProjectPrivate) }
	for name, lost := range map[string]struct {
		before, take func(*testing.T, *lostProjectRig)
	}{
		"":                               {take: hiddenLater},
		", with another project private": {before: hidden, take: hiddenLater},
		", by a limit": {
			before: func(t *testing.T, rig *lostProjectRig) {
				testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), bob, "full", "OPEN")
				rig.list(t, access.PrincipalPerson, bob)
			},
			take: func(t *testing.T, rig *lostProjectRig) {
				limited(t, rig)
				rig.passAccessRefresh(t)
			},
		},
	} {
		t.Run("a project whose creation the server did not hear of"+name, func(t *testing.T) {
			t.Parallel()
			rig := newLostProjectRig(t, true)
			if lost.before != nil {
				lost.before(t, rig)
			}
			page := rig.open(t, bob)
			page.subscribe(t, nil)
			later := testserver.CreatePlainIssue(t, rig.Handler, "LATER")
			page.through(t, apitest.SeedEvents(t, rig.Database, later, 1, 0))
			page.forget()
			lost.take(t, rig)
			page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
			if page.ends != 1 || page.rereads != 1 || page.names("LATER") {
				t.Errorf("the subscription ended %d times, told the page %d times to read again and named LATER: %t, want once, once and never",
					page.ends, page.rereads, page.names("LATER"))
			}
		})
	}
	t.Run("found by the check while requests hold every connection", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		served := storetest.Reopened(t, database, func(*pgxpool.Config) {})
		rig := newLostProjectRigOn(t, served, true, testserver.TestServerOptions{}, nil)
		rig.Database = database
		hold, _ := rig.holdRelay(t)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		page.forget()
		storetest.HoldRequestConnections(t, served.Pool)
		hold()
		rig.hideVault(t)
		rig.passAccessRefresh(t)
		page.step(t)
		if page.ends != 1 || page.rereads != 1 {
			t.Errorf("the subscription ended %d times and told the page %d times to read again, want once each", page.ends, page.rereads)
		}
	})
	t.Run("a list written after a statement alone hid the project", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, true)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VAULT'`); err != nil {
			t.Fatal(err)
		}
		rig.list(t, access.PrincipalPerson, carol)
		page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		if page.ends != 1 || page.names("VAULT") {
			t.Errorf("the subscription ended %d times and named VAULT: %t, want once and never: %s", page.ends, page.names("VAULT"), page.frames)
		}
	})
	t.Run("a change whose payload does not decode", func(t *testing.T) {
		t.Parallel()
		logs := &logtest.Recorder{}
		rig := newLostProjectRigOn(t, storetest.Open(t), false, testserver.TestServerOptions{Logger: slog.New(logs)}, nil)
		rig.hideVault(t)
		hold, resume := rig.holdRelay(t)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		hold()
		listed(access.PrincipalPerson, carol)(t, rig)
		change := apitest.EventHead(t, rig.Database)
		apitest.SeedExec(t, rig.Database, "the access change of VAULT does not decode",
			`update events set payload = '{"project":"OPEN","change":7,"visibility":"private"}' where id = $1 and type = 'project.access_changed'`, change)
		resume()
		last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
		if got := page.through(t, last); slices.Contains(got, change) || page.ends != 0 {
			t.Errorf("the page got the events %v and %d ends, want no event %d and no end", got, page.ends, change)
		}
		if !warnsOfEvent(logs, "dispatch: decode event payload", change, model.ProjectAccessChangedEventType) {
			t.Errorf("no warning of the log names the change %d that does not decode", change)
		}
	})
	t.Run("a page opened before the relay reaches the loss", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, false)
		hold, resume := rig.holdRelay(t)
		keeps := rig.open(t, "alice")
		keeps.subscribe(t, nil)
		hold()
		rig.hideVault(t)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		resume()
		last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
		page.through(t, last)
		if page.ends != 0 || page.rereads != 1 || page.names("VAULT") {
			t.Errorf("the subscription ended %d times, told the page %d times to read again and named VAULT: %t, want no end, once and never",
				page.ends, page.rereads, page.names("VAULT"))
		}
		if keeps.through(t, last); !keeps.names("VAULT") {
			t.Errorf("the page of a reader of VAULT got no event of the loss: %s", keeps.frames)
		}
	})
	t.Run("a page resumed by a limited member who is a full one when the relay reaches the loss", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, true)
		testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), bob, "full", "OPEN")
		hold, resume := rig.holdRelay(t)
		keeps, page := rig.open(t, "alice"), rig.open(t, bob)
		keeps.subscribe(t, nil)
		rig.Sockets(t, 2)
		since := apitest.EventHead(t, rig.Database)
		hold()
		rig.hideVault(t)
		limited(t, rig)
		rig.passAccessRefresh(t)
		page.subscribe(t, &since)
		rig.setMemberKind(t, bob, model.MemberFull)
		rig.passAccessRefresh(t)
		resume()
		page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		if page.ends != 0 || page.rereads != 1 || page.names("VAULT") {
			t.Errorf("the subscription ended %d times, told the page %d times to read again and named VAULT: %t, want no end, once and never",
				page.ends, page.rereads, page.names("VAULT"))
		}
	})
}

func TestAViewGoesOnPastAChangeOfAccessThatNobodyCanRead(t *testing.T) {
	t.Parallel()
	const unreadable = `{"visibility": 1}`
	for name, private := range map[string]bool{"while everything is public": false, "beside a private project": true} {
		t.Run("an open view "+name, func(t *testing.T) {
			t.Parallel()
			rig := newLostProjectRig(t, true)
			if private {
				rig.hideVault(t)
			}
			page := rig.open(t, bob)
			page.subscribe(t, nil)
			page.forget()
			change := rig.storeEvent(t, "OPEN", model.ProjectAccessChangedEventType, unreadable)
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			if got := page.through(t, last); !slices.Equal(got, []int64{change, last}) || page.ends != 0 {
				t.Errorf("bob got the events %v and the view ended %d times, want %d, %d and no end", got, page.ends, change, last)
			}
		})
		t.Run("a view that starts again from before it "+name, func(t *testing.T) {
			t.Parallel()
			rig := newLostProjectRig(t, true)
			if private {
				rig.hideVault(t)
			}
			since := apitest.EventHead(t, rig.Database)
			change := rig.storeEvent(t, "OPEN", model.ProjectAccessChangedEventType, unreadable)
			page := rig.open(t, bob)
			page.subscribe(t, &since)
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			if got := page.through(t, last); !slices.Equal(got, []int64{change, last}) || page.ends != 0 || page.rereads != 0 {
				t.Errorf("bob got the events %v, the view ended %d times and told the page %d times to read again, want %d, %d and neither",
					got, page.ends, page.rereads, change, last)
			}
		})
	}
	t.Run("a reader who lost a project at that moment", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, true)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		page.forget()
		apitest.SeedExec(t, rig.Database, "hide VAULT by a statement alone", `update projects set visibility = 'private' where key = 'VAULT'`)
		change := rig.storeEvent(t, "OPEN", model.ProjectAccessChangedEventType, unreadable)
		apitest.SeedEvents(t, rig.Database, rig.vault, 1, 0)
		last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
		if got := page.through(t, last); !slices.Equal(got, []int64{change, last}) || page.ends != 1 || page.names("VAULT") {
			t.Errorf("bob got the events %v, the view ended %d times and named VAULT: %t, want %d and %d after one end, and never: %s",
				got, page.ends, page.names("VAULT"), change, last, page.frames)
		}
	})
}

func TestAProjectMadeAgainAsPrivateShowsNothingToAnOutsider(t *testing.T) {
	t.Parallel()
	rig := newLostProjectRig(t, true)
	outsider, owner := rig.open(t, bob), rig.open(t, "alice")
	for _, page := range []*feedPage{outsider, owner} {
		page.subscribe(t, nil)
		page.forget()
	}
	rig.write(t, "make GONE again", func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
		restored, err := access.RestorePrivate(t.Context(), tx, broker, access.LostPrivacy{Project: "GONE", Revision: 1, State: "committed"}, []string{"alice"})
		if err == nil && restored.Event.Type != model.ProjectCreatedEventType {
			return fmt.Errorf("the restore answered %+v, want a %s", restored, model.ProjectCreatedEventType)
		}
		return err
	})
	rig.storeEvent(t, "GONE", "project.updated", `{"name": "GONE"}`)
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	if got := outsider.through(t, last); !slices.Equal(got, []int64{last}) || outsider.ends != 0 {
		t.Errorf("bob got the events %v and the view ended %d times, want %d alone and no end: %s", got, outsider.ends, last, outsider.frames)
	}
	if got := owner.through(t, last); len(got) != 3 || owner.events[0].Type != model.ProjectCreatedEventType {
		t.Errorf("the owner of GONE got the events %v, want its creation, its change and %d: %s", got, last, owner.frames)
	}
}

func TestARemovedMembersFeedNamesNothingOfTheProject(t *testing.T) {
	t.Parallel()
	const vaultName = "The quiet works"
	for _, tc := range []struct {
		name             string
		away, noticeLost bool
	}{
		{name: "live"},
		{name: "in the replay of a page that was away", away: true},
		{name: "with the notice of the loss lost", noticeLost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLostProjectRig(t, tc.noticeLost)
			apitest.SeedExec(t, rig.Database, "name VAULT", `update projects set name = $1 where key = 'VAULT'`, vaultName)
			testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), bob, "full", "VAULT")
			rig.hideVault(t)
			since := apitest.EventHead(t, rig.Database)
			pages := map[string]*feedPage{}
			open := func(since *int64) {
				for _, login := range []string{bob, "alice"} {
					pages[login] = rig.open(t, login)
					pages[login].subscribe(t, since)
				}
			}
			if !tc.away {
				open(nil)
				for _, page := range pages {
					page.forget()
				}
			}
			rig.write(t, "take bob off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", access.PrincipalPerson, bob, by)
				return err
			})
			apitest.RenameIssue(t, rig.Handler, rig.vault, "A title after the removal")
			apitest.RequireTaken(t, "give VAULT a repository", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
				"/api/v2/projects/VAULT", map[string]any{"default_repository": "acme/works"}, "alice"), http.StatusOK)
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			if tc.away {
				open(&since)
			}
			if got := pages[bob].through(t, last); !slices.Equal(got, []int64{last}) || pages[bob].names("VAULT") || pages[bob].names(vaultName) {
				t.Errorf("the removed member got the events %v, want %d alone and no frame that names VAULT: %s", got, last, pages[bob].frames)
			}
			if pages[bob].rereads != 1 {
				t.Errorf("the removed member's page was told %d times to read again, want once", pages[bob].rereads)
			}
			pages["alice"].through(t, last)
			var types []string
			for _, event := range pages["alice"].events[:len(pages["alice"].events)-1] {
				types = append(types, event.Type)
			}
			if want := []string{"project.access_changed", "issue.updated", "project.updated"}; !slices.Equal(types, want) || !pages["alice"].names(vaultName) {
				t.Errorf("the page of a reader of VAULT got %v before the last event, want %v and VAULT's name: %s", types, want, pages["alice"].frames)
			}
		})
	}
}
