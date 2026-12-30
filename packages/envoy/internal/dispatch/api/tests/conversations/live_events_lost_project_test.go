//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	case api.LiveEventsStart:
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
	case api.LiveEnded:
		if frame.Reason != api.LiveEndedBehindForTest {
			t.Fatalf("the subscription ended as %q, want %q", frame.Reason, api.LiveEndedBehindForTest)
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
	*core.EventStreamRelayAroundPageForTest(*api.ServerEventRelayForTest(rig.Served)) = func() func() {
		if held.Load() {
			<-resumed
		}
		return nil
	}
	return func() { held.Store(true) }, resume
}

func (rig *lostProjectRig) broker() *events.Broker { return api.ServerDepsForTest(rig.Served).Events }

func (rig *lostProjectRig) passAccessRefresh(t *testing.T) {
	t.Helper()
	due := rig.fake.Now().Add(api.SocketAccessRefreshIntervalForTest)
	rig.fake.AwaitArmedAt(t, "the check of open sockets' access", due)
	readers := api.ServerSocketAccessForTest(rig.Served).Epoch()
	rig.fake.Set(due)
	testwait.Receive(t, "the end of the readers from before the check", readers)
	rig.fake.AwaitArmedAt(t, "the check after this one", due.Add(api.SocketAccessRefreshIntervalForTest))
}

func (rig *lostProjectRig) write(t *testing.T, what string, change func(tx pgx.Tx, broker *events.Broker, by model.Actor) error) {
	t.Helper()
	apitest.AccessWrite(t, rig.Database, what, func(tx pgx.Tx) error {
		return change(tx, rig.broker(), model.Actor{Kind: "user", ID: "alice"})
	})
}

func (rig *lostProjectRig) hideVault(t *testing.T) {
	t.Helper()
	rig.write(t, "make VAULT private", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.SetVisibility(t.Context(), tx, broker, "VAULT", model.ProjectPrivate, by)
		return err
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
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "list "+principal+" on VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
				return err
			})
		}
	}
	unlisted := func(kind, principal string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "take "+principal+" off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
				return err
			})
		}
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
	limited := func(t *testing.T, rig *lostProjectRig) {
		rig.write(t, "make bob a limited member", func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
			_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberRestricted)
			return err
		})
	}
	for _, tc := range []struct {
		name     string
		seen     []func(*testing.T, *lostProjectRig)
		lost     func(*testing.T, *lostProjectRig)
		group    bool
		everyone bool
		limited  bool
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
		{name: "the person made a limited member", lost: limited, limited: true},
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
			rig := prepared(t, tc.limited)
			since := apitest.EventHead(t, rig.Database)
			pages := map[string]*feedPage{}
			if tc.limited {
				pages[bob] = rig.open(t, bob)
				rig.Sockets(t, 1)
			}
			tc.lost(t, rig)
			if tc.limited {
				rig.passAccessRefresh(t)
			}
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			for login, readsAgain := range map[string]bool{bob: true, carol: tc.group || tc.everyone, "alice": tc.group} {
				page := pages[login]
				if page == nil {
					page = rig.open(t, login)
				}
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
	hiddenLater := func(t *testing.T, rig *lostProjectRig) {
		rig.write(t, "make LATER private", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
			_, _, err := access.SetVisibility(t.Context(), tx, broker, "LATER", model.ProjectPrivate, by)
			return err
		})
	}
	for name, lost := range map[string]struct {
		before, take func(*testing.T, *lostProjectRig)
	}{
		"":                               {take: hiddenLater},
		", with another project private": {before: hidden, take: hiddenLater},
		", by a limit": {
			before: func(t *testing.T, rig *lostProjectRig) {
				testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), bob, "full", "OPEN")
				listed(access.PrincipalPerson, bob)(t, rig)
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
	t.Run("a list written after a statement alone hid the project", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, true)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VAULT'`); err != nil {
			t.Fatal(err)
		}
		listed(access.PrincipalPerson, carol)(t, rig)
		page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		if page.ends != 1 || page.names("VAULT") {
			t.Errorf("the subscription ended %d times and named VAULT: %t, want once and never: %s", page.ends, page.names("VAULT"), page.frames)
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
		rig.write(t, "make bob a full member", func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
			_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberFull)
			return err
		})
		rig.passAccessRefresh(t)
		resume()
		page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		if page.ends != 0 || page.rereads != 1 || page.names("VAULT") {
			t.Errorf("the subscription ended %d times, told the page %d times to read again and named VAULT: %t, want no end, once and never",
				page.ends, page.rereads, page.names("VAULT"))
		}
	})
	t.Run("a change of access that nobody can read", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, false)
		page := rig.open(t, bob)
		page.subscribe(t, nil)
		apitest.SeedExec(t, rig.Database, "write a change of access whose payload is not one", `
			insert into events (project_key, seq, type, actor, payload, notify)
			values ('OPEN', 1000, $1, '{"kind": "user", "id": "alice"}', '{"visibility": 1}', false)
		`, model.ProjectAccessChangedEventType)
		if reason := page.client.EndedAs(t, "events"); reason != api.LiveEndedBehindForTest {
			t.Errorf("the subscription ended as %q, want %q", reason, api.LiveEndedBehindForTest)
		}
	})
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
			apitest.RequireTaken(t, "give VAULT a repository", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
				"/api/v1/projects/VAULT/default-repository", map[string]any{"repo": "acme/works"}, "alice"), http.StatusOK)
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
