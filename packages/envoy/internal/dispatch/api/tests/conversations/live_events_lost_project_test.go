//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", bob, carol)
	fake := clocktest.New(time.Now())
	options := testserver.TestServerOptions{
		Store: database, SocketAccessClock: fake, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}
	notices := apitest.NewNoticeHub(database)
	if !noticeLost {
		options.Notices = notices.Hub
	}
	rig := &lostProjectRig{fake: fake, LiveSocketRig: testserver.NewLiveSocketRig(t, options, nil)}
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
}

func (rig *lostProjectRig) exec(t *testing.T, statement string, arguments ...any) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(t.Context(), statement, arguments...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (rig *lostProjectRig) newestSwitch(t *testing.T) (revision int64) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select revision from project_privacy_preparations where project_key = 'VAULT' order by revision desc limit 1
	`).Scan(&revision); err != nil {
		t.Fatalf("read VAULT's newest switch: %v", err)
	}
	return revision
}

func (rig *lostProjectRig) restoreVault(t *testing.T, revision int64, state string, want access.Restoration) {
	t.Helper()
	rig.write(t, "restore VAULT", func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
		restored, err := access.RestorePrivate(t.Context(), tx, broker, access.LostPrivacy{Project: "VAULT", Revision: revision, State: state}, nil)
		if err == nil && restored.Did != want {
			t.Errorf("the restore did %d, want %d", restored.Did, want)
		}
		return err
	})
}

func (page *feedPage) accessChanges(t *testing.T) (changes []string) {
	t.Helper()
	for _, event := range page.events {
		if event.Type != access.ProjectChanged {
			continue
		}
		var payload model.ProjectAccessEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s: %v", event.Payload, err)
		}
		changes = append(changes, payload.Change)
	}
	return changes
}

func TestOnlyAWriteThatHidesTheProjectTellsThePageToReadAgain(t *testing.T) {
	t.Parallel()
	errNothingWritten := errors.New("the switch did not move on")
	hidden := func(t *testing.T, rig *lostProjectRig) { rig.hideVault(t) }
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *lostProjectRig)
		step    func(*testing.T, *lostProjectRig)
		change  string
		told    int
	}{
		{name: "the switch begins again", prepare: hidden, change: "private_switch", step: func(t *testing.T, rig *lostProjectRig) {
			revision := rig.newestSwitch(t)
			rig.write(t, "begin VAULT's switch again", func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
				_, changed, err := access.RestartSwitch(t.Context(), tx, broker, "VAULT", revision, "preparing")
				if err == nil && !changed {
					return errNothingWritten
				}
				return err
			})
		}},
		{name: "the switch ends", prepare: hidden, change: "private_switch", step: func(t *testing.T, rig *lostProjectRig) {
			revision := rig.newestSwitch(t)
			rig.exec(t, `insert into project_privacy_acks (project_key, revision, store, held, acked_at) values ('VAULT', $1, 'sessions', 'held', now())`, revision)
			rig.write(t, "end VAULT's switch", func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
				ended, err := access.FinishSwitch(t.Context(), tx, "VAULT", revision, access.SwitchConditions{
					Events: broker, Stores: []string{"sessions"},
					Checks:  []access.SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) { return "", nil }},
					Confirm: func(context.Context) (bool, error) { return true, nil },
				})
				if err == nil && !ended.Finished {
					return errNothingWritten
				}
				return err
			})
		}},
		{name: "a restore finds the project private", prepare: hidden, change: "private_switch", step: func(t *testing.T, rig *lostProjectRig) {
			rig.restoreVault(t, rig.newestSwitch(t)+1, "committed", access.PrivacyRestored)
		}},
		{name: "a restore takes a public project back to private", change: "visibility", told: 1,
			prepare: func(t *testing.T, rig *lostProjectRig) {
				rig.hideVault(t)
				rig.exec(t, `update projects set visibility = 'public' where key = 'VAULT'`)
			},
			step: func(t *testing.T, rig *lostProjectRig) {
				rig.restoreVault(t, rig.newestSwitch(t), "preparing", access.PrivacyRestored)
			}},
		{name: "a restore finds a project that a statement alone hid", change: "visibility", told: 1,
			prepare: func(*testing.T, *lostProjectRig) {},
			step: func(t *testing.T, rig *lostProjectRig) {
				rig.exec(t, `update projects set visibility = 'private' where key = 'VAULT'`)
				rig.restoreVault(t, 0, "", access.PrivacyRecorded)
			}},
	} {
		for _, away := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/while the page is open", true: "/while the page is away"}[away], func(t *testing.T) {
				t.Parallel()
				rig := newLostProjectRig(t, false)
				tc.prepare(t, rig)
				since := apitest.EventHead(t, rig.Database)
				if away {
					tc.step(t, rig)
				}
				reader, keeps := rig.open(t, bob), rig.open(t, "alice")
				for _, page := range []*feedPage{reader, keeps} {
					if away {
						page.subscribe(t, &since)
						continue
					}
					page.subscribe(t, nil)
					page.forget()
				}
				if !away {
					tc.step(t, rig)
				}
				last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				reader.through(t, last)
				keeps.through(t, last)
				ends := tc.told
				if away {
					ends = 0
				}
				if reader.ends != ends || reader.rereads != tc.told || reader.names("VAULT") {
					t.Errorf("bob's subscription ended %d times, told the page %d times to read again and named VAULT: %t, want %d, %d and never: %s",
						reader.ends, reader.rereads, reader.names("VAULT"), ends, tc.told, reader.frames)
				}
				if changes := keeps.accessChanges(t); keeps.ends != 0 || keeps.rereads != 0 || !slices.Equal(changes, []string{tc.change}) {
					t.Errorf("alice's subscription ended %d times, told the page %d times to read again and got the changes %q, want neither and %q",
						keeps.ends, keeps.rereads, changes, tc.change)
				}
			})
		}
	}
}
