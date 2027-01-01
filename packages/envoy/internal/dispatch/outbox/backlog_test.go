package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

// ampleBudget leaves a read all the time a loaded machine needs, in a test whose subject is not the
// budget.
const ampleBudget = time.Minute

func unsentKinds(t testing.TB, deps Deps) map[string]unsentKind {
	t.Helper()
	var kinds map[string]unsentKind
	if err := readOwed(context.Background(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		var err error
		kinds, err = reader.kinds(ctx)
		return err
	}); err != nil {
		t.Fatalf("read the unsent events by destination: %v", err)
	}
	return kinds
}

func unsentCounts(t testing.TB, deps Deps) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for name, kind := range unsentKinds(t, deps) {
		counts[name] = kind.count
	}
	return counts
}

func requireUnsent(t *testing.T, deps Deps, state string, want map[string]int64) {
	t.Helper()
	if got := unsentCounts(t, deps); !maps.Equal(got, want) {
		t.Fatalf("%s: the outbox owes %v by destination, want %v", state, got, want)
	}
}

type vacantRoleClaims struct{}

func (vacantRoleClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{}, nil
}

// Each event counts once under each kind of destination it owes before any batch has read it, while
// its row records nothing owed, and the read writes nothing to the row. A batch whose every send
// fails then records what the events owe, and the counts stay the same.
func TestTheBacklogIsTheSameBeforeAndAfterTheFirstRecord(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	routed := func(actor model.Actor) func(*testing.T, *store.Store) []model.Event {
		return func(t *testing.T, database *store.Store) []model.Event {
			if actor.Kind != "session" {
				return routedEvents(t, database, events.NewBroker(), "T-1", role, actor, 50)
			}
			seedIssue(t, database, "T-1", new("role:"+role))
			written := make([]model.Event, 50)
			for index := range written {
				written[index] = model.Event{
					IssueKey: new("T-1"), Type: "child.status", Actor: actor,
					Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
				}
			}
			return appendEvents(t, database, events.NewBroker(), written...)
		}
	}
	for _, tc := range []struct {
		name   string
		claims roleresolution.ClaimStore
		seed   func(*testing.T, *store.Store) []model.Event
		want   map[string]int64
	}{
		{
			name: "a session's route",
			seed: func(t *testing.T, database *store.Store) []model.Event {
				seedIssue(t, database, "T-1", new("session:s1"))
				return messagesOn(t, database, "T-1", 50)
			},
			want: map[string]int64{sendOwnerTopic: 50, sendSession: 50},
		},
		{name: "a live role's route", seed: routed(backlogAlice), want: map[string]int64{sendOwnerTopic: 50, sendRoleForward: 50}},
		{name: "a vacant role's route", claims: vacantRoleClaims{}, seed: routed(backlogAlice), want: map[string]int64{sendOwnerTopic: 50, sendRoleForward: 50}},
		{name: "the route of a role whose holder cannot be read", claims: unreadableRoleClaims{}, seed: routed(backlogAlice), want: map[string]int64{sendOwnerTopic: 50, sendRoleForward: 50}},
		{name: "the route of a role whose holder wrote the events", seed: routed(model.Actor{Kind: "session", ID: roleHolder}), want: map[string]int64{sendOwnerTopic: 50}},
		{
			name:   "the route of a role no claim can name",
			claims: vacantRoleClaims{},
			seed: func(t *testing.T, database *store.Store) []model.Event {
				return routedEvents(t, database, events.NewBroker(), "T-1", "-"+role, backlogAlice, 50)
			},
			want: map[string]int64{sendOwnerTopic: 50},
		},
		{
			name: "another issue's wake",
			seed: func(t *testing.T, database *store.Store) []model.Event {
				seedIssue(t, database, "T-1", nil)
				seedSecondIssue(t, database, "T-9")
				if _, err := database.Pool.Exec(t.Context(), `update issues set parent_key = 'T-9' where key = 'T-1'`); err != nil {
					t.Fatalf("give T-1 its parent: %v", err)
				}
				return []model.Event{appendEvent(t, database, events.NewBroker(), model.Event{
					IssueKey: new("T-1"), Type: "issue.updated", Actor: backlogAlice, Payload: model.IssueEventPayload{Changed: []string{"status"}},
				})}
			},
			want: map[string]int64{sendOwnerTopic: 1, sendTaskDependency: 1},
		},
		{
			name:   "a controller feed, which goes to no owner topic",
			claims: vacantRoleClaims{},
			seed: func(t *testing.T, database *store.Store) []model.Event {
				seedIssue(t, database, "TT-1", nil)
				return []model.Event{appendFeedCopy(t, &roleRig{database: database, broker: events.NewBroker()}, backlogAlice)}
			},
			want: map[string]int64{sendRoleForward: 1},
		},
	} {
		for _, mode := range deliveryWriteModes() {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				deliveryWriteActivate(t, database, mode)
				deps := withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{failures: 1 << 30}, Broker: events.NewBroker()})
				if tc.claims != nil {
					deps.RoleClaims = tc.claims
				}
				written := tc.seed(t, database)
				_, _, version := deliveryRecord(t, database, written[0].ID)
				requireUnsent(t, deps, "before any batch", tc.want)
				owed, attempts, after := deliveryRecord(t, database, written[0].ID)
				if !slices.Equal(owed, []string{"<null>"}) || attempts != 0 || after != version {
					t.Fatalf("the read left the first event owing %v after %d attempts (version %s, was %s), want its row untouched", owed, attempts, after, version)
				}
				holding(t, deps).scan(t.Context(), unfenced{})
				if owed, _, _ := deliveryRecord(t, database, written[0].ID); slices.Equal(owed, []string{"<null>"}) {
					t.Fatal("control: the batch recorded nothing the first event owes")
				}
				requireUnsent(t, deps, "after a batch that reached nothing", tc.want)
			})
		}
	}
}

func deliveryRecord(t *testing.T, database *store.Store, id int64) (owed []string, attempts int, version string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(owed_keys, array['<null>']), attempt_count, xmin::text
		from event_delivery_state where id = $1`, id).Scan(&owed, &attempts, &version); err != nil {
		t.Fatalf("read the delivery state of event %d: %v", id, err)
	}
	return owed, attempts, version
}

func TestTheBacklogCountsAMentionedSessionOnce(t *testing.T) {
	t.Parallel()
	for _, route := range []bool{true, false} {
		t.Run(fmt.Sprintf("route=%v", route), func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				state string
				want  map[string]int64
			}{
				{model.DeliveryStatePending, map[string]int64{sendOwnerTopic: 1, sendIntent: 1}},
				{model.DeliveryStateSent, map[string]int64{sendOwnerTopic: 1}},
				{model.DeliveryStateFailed, map[string]int64{sendOwnerTopic: 1, sendSession: 1}},
			} {
				t.Run(tc.state, func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					seedIssue(t, database, "T-1", nil)
					var ask *string
					if route {
						if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'session:s1' where key = 'T-1'`); err != nil {
							t.Fatalf("route the issue to s1: %v", err)
						}
					} else {
						ask = new(seedAsk(t, database, "T-1", backlogAlice, "Who reads this?"))
						seedFollower(t, database, *ask, "s1")
					}
					comment := seedThreadComment(t, database, "T-1", "", backlogAlice, nil)
					if _, err := database.Pool.Exec(t.Context(), `update comments set ask_id = $2 where id = $1`, comment, ask); err != nil {
						t.Fatalf("put the comment in its thread: %v", err)
					}
					event := appendCommentEvent(t, database, events.NewBroker(), "comment.created", backlogAlice, model.Comment{ID: comment, AskID: ask}, "s1")
					seedMentionDelivery(t, database, comment, "s1", model.DeliveryStatePending)
					seedIntents(t, database, event, comment)
					if tc.state != model.DeliveryStatePending {
						settleMentions(t, database, comment, tc.state)
					}
					requireUnsent(t, withHeldRoles(Deps{Store: database}), "the mention "+tc.state, tc.want)
				})
			}
		})
	}
}

// A direct message's event has no owner, so it goes to no topic and its deliveries are all it owes.
// They count once for the event, and a delivery that names no event counts by itself.
func TestTheBacklogCountsADirectMessageAsItsDeliveryAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		Type: "message.created", Actor: backlogAlice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), Body: "For you.", Target: new("session:s1")}},
	})
	oweDelivery(t, database, &event.ID, "s1", event.CreatedAt)
	oweDelivery(t, database, &event.ID, "s2", event.CreatedAt)
	oweDelivery(t, database, nil, "s1", event.CreatedAt)
	requireUnsent(t, withHeldRoles(Deps{Store: database}), "a direct message", map[string]int64{sendIntent: 2})
}

// The outbox sends a session no copy of an event of a project that the session's person may not see, so it owes
// none. Where nothing can say what the person may see, a read of what is owed fails: with the copy or without it,
// its answer could be wrong.
func TestTheBacklogLeavesOutACopyWhosePersonMayNotSeeTheProject(t *testing.T) {
	t.Parallel()
	const outsider = "of-an-outsider"
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:"+outsider))
	placeSessions(t, database, map[string][]string{outsider: {tieToOutsider}})
	messagesOn(t, database, "T-1", 1)
	deps := withHeldRoles(Deps{Store: database})
	requireUnsent(t, deps, "while the project is public", map[string]int64{sendOwnerTopic: 1, sendSession: 1})
	execAll(t, database, projectClosed)
	requireUnsent(t, deps, "once the project is private", map[string]int64{sendOwnerTopic: 1})

	deps.Store = tracedStore(t, database, &copiesQuestions{fail: true})
	if err := readOwed(t.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		_, err := reader.kinds(ctx)
		return err
	}); err == nil {
		t.Error("the backlog is counted though nothing says who may see the project")
	}
	if owed, err := OldestOwed(t.Context(), deps); err == nil {
		t.Errorf("the oldest owed is %+v though nothing says who may see the project", owed)
	}
}

// A lane reads its first 100 events, so the 50 behind them are in no batch's list. They count.
func TestTheBacklogCountsEventsPastTheWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	messagesOn(t, database, "T-1", batchSize+50)
	deps := withHeldRoles(Deps{Store: database, Broker: events.NewBroker(), Publisher: &recordingPublisher{failTopic: contracts.LegacyAgentSubject("s1")}})
	holding(t, deps).scan(t.Context(), unfenced{})
	if count := unsentKinds(t, deps)[sendSession].count; count != batchSize+50 {
		t.Fatalf("the outbox owes %d session copies, want all %d", count, batchSize+50)
	}
}

// What an event owes can change with no event of its owner, which leaves its record as current as
// before by last_seq: the read takes the dependents there are now. The session is the one the
// event's write recorded, and the one there is now for an event that has no recipients recorded.
func TestTheBacklogReadsNoStaleRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		marked  bool
		session string
	}{
		{"an event whose write recorded its recipients", true, "s1"},
		{"an event an older build wrote", false, "s2"},
	} {
		for _, mode := range deliveryWriteModes() {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				deliveryWriteActivate(t, database, mode)
				seedIssue(t, database, "T-1", new("session:s1"))
				seedSecondIssue(t, database, "T-9")
				broker := events.NewBroker()
				if tc.marked {
					broker.RecordRecipients()
				}
				event := appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "issue.updated", Actor: backlogAlice, Payload: model.IssueEventPayload{Changed: []string{"status"}},
				})
				deps := withHeldRoles(Deps{Store: database, Broker: events.NewBroker(), Publisher: &recordingPublisher{failures: 1 << 30}})
				holding(t, deps).scan(t.Context(), unfenced{})
				requireUnsent(t, deps, "after the record", map[string]int64{sendOwnerTopic: 1, sendSession: 1})
				recorded, _, _ := deliveryRecord(t, database, event.ID)
				if _, err := database.Pool.Exec(t.Context(), `update issues set parent_key = 'T-9', route = 'session:s2' where key = 'T-1'`); err != nil {
					t.Fatalf("move T-1's parent and route: %v", err)
				}
				if owed, _, _ := deliveryRecord(t, database, event.ID); !slices.Equal(owed, recorded) {
					t.Fatalf("control: the record moved from %v to %v with the issue", recorded, owed)
				}
				requireUnsent(t, deps, "after the issue's parent and route moved", map[string]int64{sendOwnerTopic: 1, sendTaskDependency: 1, sendSession: 1})
				oldest, err := OldestOwed(t.Context(), deps)
				if err != nil {
					t.Fatalf("read the oldest owed: %v", err)
				}
				if want := (OwedDestination{Kind: sendSession, Key: contracts.LegacyAgentSubject(tc.session)}); !slices.Contains(oldest.Destinations, want) {
					t.Fatalf("the event owes %+v, want %+v among them", oldest.Destinations, want)
				}
			})
		}
	}
}

func requireBacklogSample(t *testing.T, registry *metrics.Registry, state string, sampled bool, failures float64) {
	t.Helper()
	text := string(registry.Text(UnsentMetric, UnsentAgeMetric, UnsentReadAtMetric))
	for _, sample := range []string{"\n" + UnsentMetric + "{", "\n" + UnsentAgeMetric + "{", "\n" + UnsentReadAtMetric + " "} {
		if strings.Contains(text, sample) != sampled {
			t.Fatalf("%s: a sample like %q is served: %v, want %v:\n%s", state, strings.TrimSpace(sample), !sampled, sampled, text)
		}
	}
	if got := metricValue(t, registry, UnsentReadFailuresMetric); got != failures {
		t.Fatalf("%s: %v failed reads counted, want %v", state, got, failures)
	}
}

// A read that cannot name what every event owes serves nothing at all and counts one failure: a
// canceled read, one whose recipient read Postgres refused, one past its budget, and one that
// cannot tell whether a role's holder wrote the event. The next whole read serves every kind again.
func TestAnIncompleteBacklogReadServesNoSample(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	writer := model.Actor{Kind: "session", ID: "session-spec"}
	seedIssue(t, database, "T-1", nil)
	spec := seedSpec(t, database, "T-1", writer, []model.Actor{writer})
	comment := seedThreadComment(t, database, "T-1", "", backlogAlice, nil)
	// A marked event reads no credits, so an unmarked one is what a broken credits read can stop.
	unmark(t, database, appendCommentEvent(t, database, broker, "comment.created", backlogAlice, model.Comment{ID: comment}).ID)
	seedSecondIssue(t, database, "T-2")
	if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:reviewer' where key = 'T-2'`); err != nil {
		t.Fatalf("route T-2 to its role: %v", err)
	}
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})

	deps := withHeldRoles(Deps{Store: database})
	registry, fake := metrics.New(), clocktest.New(fixtureTime)
	read := newBacklog(fake)
	read.budget = ampleBudget
	read.register(registry, func() bool { return true })
	requireBacklogSample(t, registry, "before the first read", false, 0)
	whole := func(state string, failures float64) {
		t.Helper()
		read.readAt(t.Context(), deps, fake.Now())
		requireBacklogSample(t, registry, state, true, failures)
	}
	whole("the first read", 0)
	for _, name := range append([]string{metrics.Other}, destinationKinds...) {
		if text := string(registry.Text(UnsentMetric)); !strings.Contains(text, "\n"+UnsentMetric+`{destination="`+name+`"} `) {
			t.Fatalf("a whole read serves no count of %s:\n%s", name, text)
		}
	}

	ended, end := context.WithCancel(t.Context())
	end()
	read.readAt(ended, deps, fake.Now())
	requireBacklogSample(t, registry, "a canceled read", false, 1)
	whole("the read after it", 1)

	breakDocumentCredits(t, database, spec)
	read.readAt(t.Context(), deps, fake.Now())
	requireBacklogSample(t, registry, "a refused recipient read", false, 2)
	repairDocumentCredits(t, database, spec)
	whole("the read after the repair", 2)

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `lock table issues in access exclusive mode`); err != nil {
		t.Fatalf("lock the issues: %v", err)
	}
	read.budget = 100 * time.Millisecond
	read.readAt(t.Context(), deps, fake.Now())
	requireBacklogSample(t, registry, "a read past its budget", false, 3)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release the issues: %v", err)
	}
	read.budget = ampleBudget
	whole("the read after the lock", 3)

	unreadable := deps
	unreadable.RoleClaims = unreadableRoleClaims{}
	read.readAt(t.Context(), unreadable, fake.Now())
	requireBacklogSample(t, registry, "a role read that decides an event", false, 4)
	whole("the read after it answered", 4)

	fake.Advance(oldestUnsentStale + time.Second)
	requireBacklogSample(t, registry, "a sample older than 30 s", false, 4)
}

func servedBacklog(budget time.Duration) (*backlog, *metrics.Registry) {
	registry, read := metrics.New(), newBacklog(clocktest.New(fixtureTime))
	read.budget = budget
	read.register(registry, func() bool { return true })
	return read, registry
}

type silentRoleClaims struct{}

func (silentRoleClaims) RoleClaim(ctx context.Context, _ string) (roleresolution.RoleClaim, error) {
	<-ctx.Done()
	return roleresolution.RoleClaim{}, ctx.Err()
}

// A person's event goes to its role whoever holds it, and a delivery to a role is owed whoever holds
// it, so a claim store that never answers hides neither their counts nor the oldest thing owed. A
// role no claim can name is owed nothing once its claim has been read, so a claim that cannot be
// read leaves that event undecided and serves nothing.
func TestARoleReadThatDecidesNothingHidesNothing(t *testing.T) {
	t.Parallel()
	t.Run("a role a claim can name", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		first := routedEvents(t, database, events.NewBroker(), "T-1", "reviewer", backlogAlice, 50)[0]
		direct := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: backlogAlice,
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: uuid.NewString(), IssueKey: new("T-1"), Body: "For the role alone.", Target: new("role:tester"),
			}},
		})
		oweDelivery(t, database, &direct.ID, "tester", direct.CreatedAt)
		if _, err := database.Pool.Exec(t.Context(), `update delivery_intents set target = 'role:tester'`); err != nil {
			t.Fatalf("address the delivery to the role: %v", err)
		}
		deps := withHeldRoles(Deps{Store: database})
		deps.RoleClaims = silentRoleClaims{}
		read, registry := servedBacklog(10 * time.Second)
		read.readAt(t.Context(), deps, read.clock.Now())
		requireBacklogSample(t, registry, "with the claim store silent", true, 0)
		for kind, want := range map[string]float64{sendOwnerTopic: 51, sendRoleForward: 50, sendIntent: 1} {
			if count := metricValue(t, registry, UnsentMetric+`{destination="`+kind+`"}`); count != want {
				t.Errorf("with the claim store silent %s counts %v events, want %v", kind, count, want)
			}
		}
		requireOldestOwed(t, deps, "with the claim store silent", &Owed{
			EventID: first.ID, Owner: "T-1", Since: first.CreatedAt,
			Destinations: []OwedDestination{
				{Kind: sendOwnerTopic, Key: model.OwedTopicFamily},
				{Kind: sendRoleForward, Key: contracts.RoleTopicPrefix + "reviewer"},
			},
		})
	})
	t.Run("a role no claim can name", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		routedEvents(t, database, events.NewBroker(), "T-1", "-reviewer", backlogAlice, 1)
		deps := withHeldRoles(Deps{Store: database})
		deps.RoleClaims = unreadableRoleClaims{}
		read, registry := servedBacklog(ampleBudget)
		read.readAt(t.Context(), deps, read.clock.Now())
		requireBacklogSample(t, registry, "with the claim unreadable", false, 1)
	})
}

// The copy a role's holder is owed of a comment that mentions the holder is the mention's to decide:
// a pending mention counts as its delivery alone, a delivered one leaves the role nothing, and a
// failed one leaves it the copy.
func TestTheBacklogCountsAMentionedRoleHolderOnce(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]map[string]int64{
		model.DeliveryStatePending: {sendOwnerTopic: 1, sendIntent: 1},
		model.DeliveryStateSent:    {sendOwnerTopic: 1},
		model.DeliveryStateFailed:  {sendOwnerTopic: 1, sendRoleForward: 1},
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", new("role:reviewer"))
			comment := seedThreadComment(t, database, "T-1", "", backlogAlice, nil)
			event := appendCommentEvent(t, database, events.NewBroker(), "comment.created", backlogAlice, model.Comment{ID: comment}, roleHolder)
			seedMentionDelivery(t, database, comment, roleHolder, model.DeliveryStatePending)
			seedIntents(t, database, event, comment)
			if state != model.DeliveryStatePending {
				settleMentions(t, database, comment, state)
			}
			requireUnsent(t, withHeldRoles(Deps{Store: database}), "the holder's mention "+state, want)
		})
	}
}

type slowRoleClaims struct{}

func (slowRoleClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	time.Sleep(time.Second)
	return roleresolution.RoleClaim{}, nil
}

// One backlog read asks for each role's holder once, 16 side by side and no more: 40 claims of a
// second each take three seconds, where one at a time would take 40 and all together one. Asked for
// again, they take none.
func TestABacklogReadAsksForSixteenHoldersAtOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		deps := withHeldRoles(Deps{})
		deps.RoleClaims = slowRoleClaims{}
		reader := newOwedReader(deps, nil)
		names := make([]string, 40)
		for index := range names {
			names[index] = fmt.Sprintf("reader-%d", index)
		}
		for _, want := range []time.Duration{3 * time.Second, 0} {
			began := time.Now()
			resolved := resolveRoles(t.Context(), reader.deps, names)
			if took := time.Since(began); took != want || len(resolved) != len(names) {
				t.Fatalf("%d of %d holders were read in %s, want all in %s", len(resolved), len(names), took, want)
			}
		}
	})
}

// The age is served to its fraction, so a limit of 2 s refuses an event 2.001 s old. An event dated
// after the read started is 0 s old, and so is a kind that counts none.
func TestTheBacklogServesAnAgeToItsFraction(t *testing.T) {
	t.Parallel()
	read, registry := servedBacklog(ampleBudget)
	at := read.clock.Now()
	for _, tc := range []struct {
		old  time.Duration
		want float64
	}{
		{1999 * time.Millisecond, 1.999},
		{2 * time.Second, 2},
		{2001 * time.Millisecond, 2.001},
		{2999 * time.Millisecond, 2.999},
		{-time.Millisecond, 0},
	} {
		read.set(at, map[string]unsentKind{sendSession: {count: 1, since: at.Add(-tc.old)}})
		for kind, want := range map[string]float64{sendSession: tc.want, sendOwnerTopic: 0} {
			if age := metricValue(t, registry, UnsentAgeMetric+`{destination="`+kind+`"}`); age != want {
				t.Errorf("with the oldest event %v old, %s is %v s old, want %v", tc.old, kind, age, want)
			}
		}
	}
}

// An event whose row cannot be read counts as other alone. A role's expired copy counts as role_kept
// although its event is sent, once for the event however many roles lost their copy of it. Each kind
// has the age of its own oldest.
func TestTheBacklogCountsUnreadableEventsAndExpiredCopies(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			requireUnreadableEventsAndExpiredCopiesCounted(t, mode)
		})
	}
}

func requireUnreadableEventsAndExpiredCopiesCounted(t *testing.T, mode string) {
	t.Helper()
	database := storetest.Open(t)
	deliveryWriteActivate(t, database, mode)
	delivery := deliveryWriteRelation(mode)
	seedIssue(t, database, "T-1", nil)
	lastUnreadable := messagesOn(t, database, "T-1", 5)[1].ID
	read, registry := servedBacklog(ampleBudget)
	at := read.clock.Now()
	for _, change := range []struct {
		what, sql string
		args      []any
	}{
		{"date the first two events", `update events set created_at = $2 where id <= $1`, []any{lastUnreadable, at.Add(-20 * time.Second)}},
		{"make the first two events unreadable", `update ` + delivery + ` set published_destinations = array[null]::text[] where id <= $1`, []any{lastUnreadable}},
		{"publish the other three", `update ` + delivery + ` set published_at = now() where id > $1`, []any{lastUnreadable}},
		{"expire two roles' copies of each of the three", `
			insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, received_at)
			select id, role, 1, 1, 'key', now(), now(), $2 from events, unnest(array['reviewer', 'tester']) role where id > $1`,
			[]any{lastUnreadable, at.Add(-30 * time.Second)}},
	} {
		if _, err := database.Pool.Exec(t.Context(), change.sql, change.args...); err != nil {
			t.Fatalf("%s: %v", change.what, err)
		}
	}
	read.readAt(t.Context(), withHeldRoles(Deps{Store: database}), at)
	requireBacklogSample(t, registry, "with every readable event sent", true, 0)
	for kind, want := range map[string]struct{ count, age float64 }{
		metrics.Other: {2, 20}, sendRoleKept: {3, 30}, sendOwnerTopic: {0, 0},
	} {
		label := `{destination="` + kind + `"}`
		if count, age := metricValue(t, registry, UnsentMetric+label), metricValue(t, registry, UnsentAgeMetric+label); count != want.count || age != want.age {
			t.Errorf("%s counts %v events, the oldest %v s old, want %v and %v s", kind, count, age, want.count, want.age)
		}
	}
}

// With one session's copies blocked, /metrics counts all 50 events under session and their age rises
// from tick to tick while the outbox keeps trying; once the block lifts and the outbox drains, both
// read 0. A read of 7 s leaves a whole 5 s before the next one starts. A process that gave the hold
// up serves nothing.
func TestTheBacklogOnMetricsRisesAndDrains(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			requireBacklogOnMetricsRisesAndDrains(t, mode)
		})
	}
}

func requireBacklogOnMetricsRisesAndDrains(t *testing.T, mode string) {
	t.Helper()
	database := storetest.Open(t)
	deliveryWriteActivate(t, database, mode)
	seedIssue(t, database, "T-1", new("session:s1"))
	fake := clocktest.New(databaseNow(t, database))
	publisher := &recordingPublisher{failTopic: contracts.LegacyAgentSubject("s1")}
	registry := metrics.New()
	gate := storetest.NewStatementGate()
	outbox := New(withHeldRoles(Deps{Store: database, UnsentReads: storetest.Traced(t, database.Pool, gate, nil), Publisher: publisher, Broker: events.NewBroker(), Listen: database.Pool.Listener, Metrics: registry}))
	outbox.backlog.clock, outbox.backlog.budget = fake, ampleBudget
	written := messagesOn(t, database, "T-1", 50)
	if _, err := database.Pool.Exec(t.Context(), `update events set created_at = $1`, fake.Now()); err != nil {
		t.Fatalf("date the events at the clock's start: %v", err)
	}
	stop := runOn(t, outbox)
	defer func() { stop() }()

	next := fake.Now().Add(owedCountRest)
	tick := func() (count, age float64) {
		t.Helper()
		fake.AwaitArmedAt(t, "the tick after the backlog's read", next)
		fake.Set(next)
		next = next.Add(owedCountRest)
		fake.AwaitArmedAt(t, "the tick after that one", next)
		return metricValue(t, registry, UnsentMetric+`{destination="session"}`), metricValue(t, registry, UnsentAgeMetric+`{destination="session"}`)
	}
	firstCount, firstAge := tick()
	secondCount, secondAge := tick()
	if firstCount != 50 || secondCount != 50 || firstAge != 5 || secondAge != 10 {
		t.Fatalf("with session s1 blocked the counts are %v and %v and the ages %v and %v, want 50 twice, at 5 s and 10 s", firstCount, secondCount, firstAge, secondAge)
	}
	publisher.setFailTopic("")
	last := written[len(written)-1].ID
	waitFor(t, "the outbox to drain", func() bool { return stateOnlyPublishedAt(t, database, last) != nil })
	if count, age := tick(); count != 0 || age != 0 {
		t.Fatalf("drained, the session count is %v and its age %v, want 0 and 0", count, age)
	}

	const slow = 7 * time.Second
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == owedRowsSQL },
		func(context.Context, *pgx.Conn) { fake.Advance(slow) })
	requireLastRead := func(state string, began time.Time) {
		t.Helper()
		if at, want := metricValue(t, registry, UnsentReadAtMetric), float64(began.UnixMilli())/1000; at != want {
			t.Fatalf("%s: the last read began at %v, want %v", state, at, want)
		}
	}
	began := next
	fake.Advance(owedCountRest)
	next = began.Add(slow + owedCountRest)
	if armed := fake.AwaitArmed(t, "the rest after a read of 7 s", 1); !armed[0].Equal(next) {
		t.Fatalf("a read that began at %v and took %v is followed by one due at %v, want %v", began, slow, armed[0], next)
	}
	requireLastRead("in the rest after a read of 7 s", began)
	due := next
	tick()
	requireLastRead("once that rest ended", due)
	stop()
	stop = func() {}
	requireBacklogSample(t, registry, "after the outbox stopped", false, metricValue(t, registry, UnsentReadFailuresMetric))
}

// An acknowledged send is timed once, under the kind the backlog counts its destination by.
func TestRoundTripsAreTimedByDestinationKind(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	trips := NewRoundTrips(registry, metrics.DefaultBuckets)
	agent := contracts.LegacyAgentSubject("s1")
	for _, send := range []bus.AcknowledgedSend{
		{Subject: "notifications.dispatch.issue.T-1.message.created"},
		{Subject: agent},
		{Subject: laneWakeSubject()},
		{Subject: agent, Request: true},
		{Subject: envoybustest.KeptRoleSubject("reviewer")},
	} {
		send.RoundTrip = 250 * time.Millisecond
		trips.Observe(send)
	}
	intentFence(Deps{RoundTrips: trips}, uuid.Nil, model.DeliveryIntent{}).Acknowledged(250 * time.Millisecond)
	intentFence(Deps{}, uuid.Nil, model.DeliveryIntent{}).Acknowledged(time.Second)
	for _, kind := range destinationKinds {
		label := `{destination="` + kind + `"}`
		if count, sum := metricValue(t, registry, RoundTripMetric+"_count"+label), metricValue(t, registry, RoundTripMetric+"_sum"+label); count != 1 || sum != 0.25 {
			t.Errorf("%s took %v sends summing %v s, want one of 0.25 s", kind, count, sum)
		}
	}
}

// BenchmarkTheBacklogReadOf100000Events times whole reads of 100,000 unsent events on 100 issues,
// each owed to its owner's topics and a session, and one read of the oldest, and logs the plan of
// the count's query: once with every event's recipients recorded by its write, and once with none
// recorded. It is the least such a read costs, with the database beside it and no other lookup.
func BenchmarkTheBacklogReadOf100000Events(b *testing.B) {
	for _, marked := range []bool{true, false} {
		b.Run(fmt.Sprintf("marked=%v", marked), func(b *testing.B) { benchmarkBacklogRead(b, marked) })
	}
}

func benchmarkBacklogRead(b *testing.B, marked bool) {
	const issues, each = 100, 1000
	database := storetest.Open(b)
	statements := []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, route, created_by, rank, last_seq)
			select 'TT-' || n, 'TT', n, 'Load', 'session:reader-' || n, '{"kind":"user","id":"alice"}', 'U', %d
			from generate_series(1, %d) n`, each, issues),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'TT-' || n, seq, 'message.created', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', gen_random_uuid(), 'issue_key', 'TT-' || n, 'body', 'owed'), true
			from generate_series(1, %d) seq, generate_series(1, %d) n`, each, issues),
	}
	if marked {
		statements = append(statements,
			`insert into event_recipients_written (event_id) select id from events`,
			`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select e.id, 'session', substring(i.route from 9), 'route', 1, true, true, e.created_at
			from events e join issues i on i.key = e.issue_key`)
	}
	for _, statement := range append(statements, `analyze issues, events, event_delivery_state, event_delivery_queue, event_recipients, event_recipients_written`) {
		if _, err := database.Pool.Exec(b.Context(), statement); err != nil {
			b.Fatalf("seed the backlog: %v", err)
		}
	}
	measureBacklog(b, database, withHeldRoles(Deps{Store: database}),
		map[string]int64{sendOwnerTopic: issues * each, sendSession: issues * each})
}
