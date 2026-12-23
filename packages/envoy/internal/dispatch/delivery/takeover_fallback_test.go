package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/testnkeys"
)

// The delivery durable whose create the connection's grant refuses is created with generation 2's
// config at the start the take-over read, so the message the stream held is delivered; the refusal
// is said once, at WARN, naming the refused subject; and once the grant admits the create, the
// check after tuning.fallbackRetry lets that durable go and the next attempt creates it with this
// build's filters at generation 3.
//
// The row starts where a rollout of this build's image before its grant starts. The intake runs
// as Dispatch's NATS user under a grant from before generation 3: natsgrant.Dispatch without the
// create that names no filter, the one subject a consumer of several filter subjects is created
// on. The older build's durable is there, of generation 2's config (deliveryFallbackConfig, which
// TestTheDeliveryFallbackConfigIsGenerationTwosPinnedRow pins), bound by no process, holding a pull
// request nobody read. The intake must deliver that pull request (its head row is written) from a
// durable of generation 2's config, with one WARN and no ERROR for the create. The server then
// takes this build's grant (Granted.Regrant), and the row moves the intake's hold clock
// (heldDurable.holdClock, a fake) to its first check, past tuning.fallbackRetry, set to one check's
// span, then to the try for the durable after it, the next durableBindInterval of the tries' grid
// (clock.Ticker.Took), and a durableBindInterval at a time from there, until the durable has
// githubIntakeSubjects at generation 3; a pull request published after that is delivered. The
// moves stay short of the hold's loss deadline, as
// TestADurableLostOutsideATakeOverIsCreatedAgainAfterTheLastAckFloorRead's do. Without the
// fallback the durable stays missing after the refused create, and the first wait fails; without
// the check's retry the durable keeps generation 2's filter, and the last wait fails.
func TestADurableTheGrantRefusesIsCreatedWithGenerationTwosConfigUntilTheGrantAdmitsItsOwn(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 64)
	tuningFor(t).fallbackRetry = intakeHoldRenew
	checks := make(chan struct{}, 1)
	checked := func() {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	tuningFor(t).checked.Store(&checked)

	grants := startDispatchGrantServer(t)
	admin := grants.admin

	older := deliveryFallbackConfig(deliveryConsumerConfig(tuningFor(t)))
	if _, err := admin.JS().AddConsumer(bus.Stream, &older); err != nil {
		t.Fatalf("the admin creates the older build's durable: %v", err)
	}
	const before, after = 6401, 6402
	stored := publishPullRequestEnvelope(t, admin, "acme", "widgets", before, openedForKey(before, key, "6401640164016401640164016401640164016401"))

	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	grants.startIntake(t, ctx, pool, holdClock)

	fallback := awaitPushBound(t, admin, "", "the intake never bound its durable under the older grant")
	if fallback.Config.FilterSubject != contracts.GithubTopicPrefix+">" || len(fallback.Config.FilterSubjects) != 0 ||
		fallback.Config.Metadata[generationKey] != strconv.Itoa(deliveryFallbackGeneration) {
		t.Fatalf("under the older grant the durable has filter %q, filters %q and generation %q, want %q alone at generation %d",
			fallback.Config.FilterSubject, fallback.Config.FilterSubjects, fallback.Config.Metadata[generationKey],
			contracts.GithubTopicPrefix+">", deliveryFallbackGeneration)
	}
	if fallback.Config.OptStartSeq > stored {
		t.Fatalf("the fallback durable was created at %d, past the pull request the stream held at %d", fallback.Config.OptStartSeq, stored)
	}
	waitFor(t, func() bool { return headRows(t, ctx, pool, before) == 1 }, func() string {
		return fmt.Sprintf("%s#%d, which the stream held, has %d head rows under the older grant, want 1\n%s",
			deliveryRepo, before, headRows(t, ctx, pool, before), intakeStateReport(t, admin))
	})
	const createStep = "dispatch delivery: create NATS consumer"
	warns, createErrors := durableLines(logs(), grantRefusesConfig), durableLines(logs(), createStep)
	if len(warns) != 1 || len(createErrors) != 0 {
		t.Fatalf("under the older grant the intake logged %d refusal lines and %d create ERRORs, want 1 and 0: %v", len(warns), len(createErrors), logs())
	}
	grants.requireRefusalNamed(t, warns[0])

	grants.server.Regrant(t, grants.user(grants.head))
	holdClock.AwaitArmedAt(t, "the intake's first check of its durable", start.Add(intakeHoldRenew))
	holdClock.Set(start.Add(intakeHoldRenew))
	testwait.Receive(t, "the intake's first check, past tuning.fallbackRetry", checks)
	nextTry := start.Add(3 * durableBindInterval)
	holdClock.AwaitArmedAt(t, "the intake's try for its durable after the check", nextTry)
	holdClock.Set(nextTry)
	moveTicks(t, holdClock, durableBindInterval, func() bool {
		info, err := admin.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound && slices.Equal(info.Config.FilterSubjects, githubIntakeSubjects) &&
			info.Config.Metadata[generationKey] == strconv.Itoa(consumerConfigGeneration)
	}, func() string {
		return fmt.Sprintf("the intake never created its durable with this build's filters once the grant admitted them; its hold clock stands %s past its start: %s",
			holdClock.Now().Sub(start), consumerState(admin))
	})
	publishPullRequestEnvelope(t, admin, "acme", "widgets", after, openedForKey(after, key, "6402640264026402640264026402640264026402"))
	waitFor(t, func() bool { return headRows(t, ctx, pool, after) == 1 }, func() string {
		return fmt.Sprintf("%s#%d, published after the durable was narrowed, has %d head rows, want 1\n%s",
			deliveryRepo, after, headRows(t, ctx, pool, after), intakeStateReport(t, admin))
	})
	warns, createErrors = durableLines(logs(), grantRefusesConfig), durableLines(logs(), createStep)
	if retried := durableLines(logs(), fallbackRetried); len(warns) != 1 || len(createErrors) != 0 || len(retried) != 1 {
		t.Fatalf("by the end the intake logged %d refusal lines, %d create ERRORs and %d retries, want 1, 0 and 1: %v",
			len(warns), len(createErrors), len(retried), logs())
	}
}

// A durable of this build's config that a take-over keeps, whose update the connection's grant
// refuses, is created again with generation 2's config at its floor by the next attempt, rather
// than kept and refused again on every attempt: an update cannot change a durable's filters
// (keptConfig), so the fallback needs a create.
//
// The row makes the durable a take-over keeps (takeOverStart): this build's config, bound by no
// process, delivered more than intakeMaxAckPending stream sequences past its ack floor. The admin
// creates it, is delivered six pull requests on its deliver subject, acknowledges all but the
// first and unsubscribes. The intake runs as Dispatch's NATS user under the older grant, which
// refuses that update, as it refuses the create, since both name no filter in their subject. The
// row waits for the update's ERROR, then moves the intake's hold clock a durableBindInterval at a
// time until the durable has generation 2's config; the first pull request, never acknowledged, is
// then delivered (its head row is written), and the refusal was said once at WARN, naming the
// refused subject. Without the refusal noted in the update step, each attempt keeps the durable
// again and is refused again, and the wait for generation 2 fails.
func TestAKeptDurableWhoseUpdateTheGrantRefusesIsCreatedAgainWithGenerationTwosConfig(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 65)
	grants := startDispatchGrantServer(t)
	admin := grants.admin

	kept := deliveryConsumerConfig(tuningFor(t))
	if _, err := admin.JS().AddConsumer(bus.Stream, &kept); err != nil {
		t.Fatalf("the admin creates this build's durable: %v", err)
	}
	delivered, err := admin.Connection().SubscribeSync(kept.DeliverSubject)
	if err != nil {
		t.Fatalf("the admin subscribes the durable's deliver subject: %v", err)
	}
	const first = 6501
	for number := first; number < first+6; number++ {
		publishPullRequestEnvelope(t, admin, "acme", "widgets", number, openedForKey(number, key, strings.Repeat(strconv.Itoa(number), 10)))
	}
	for index := range 6 {
		msg, err := delivered.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the admin's delivery %d of the durable: %v", index+1, err)
		}
		if index == 0 {
			continue
		}
		if err := msg.AckSync(); err != nil {
			t.Fatalf("the admin acknowledges delivery %d: %v", index+1, err)
		}
	}
	if err := delivered.Unsubscribe(); err != nil {
		t.Fatalf("the admin unsubscribes the durable's deliver subject: %v", err)
	}
	waitFor(t, func() bool {
		info, err := admin.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && !info.PushBound && info.Delivered.Stream > info.AckFloor.Stream+intakeMaxAckPending
	}, func() string {
		return "control: the durable never read unbound and delivered more than intakeMaxAckPending past its floor, the durable a take-over keeps: " + consumerState(admin)
	})

	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	grants.startIntake(t, ctx, pool, holdClock)
	const updateStep = "dispatch delivery: update NATS consumer to take it over"
	testwait.Until(t, "the kept durable's refused update to be given up at ERROR", func() (int, bool) {
		updateErrors := len(durableLines(logs(), updateStep))
		return updateErrors, updateErrors > 0
	})
	moveTicks(t, holdClock, durableBindInterval, func() bool {
		info, err := admin.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.FilterSubject == contracts.GithubTopicPrefix+">" &&
			info.Config.Metadata[generationKey] == strconv.Itoa(deliveryFallbackGeneration)
	}, func() string {
		return fmt.Sprintf("the intake never created the durable again with generation 2's config after its update was refused; its hold clock stands %s past its start: %s",
			holdClock.Now().Sub(start), consumerState(admin))
	})
	waitFor(t, func() bool { return headRows(t, ctx, pool, first) == 1 }, func() string {
		return fmt.Sprintf("%s#%d, delivered and never acknowledged before the take-over, has %d head rows, want 1\n%s",
			deliveryRepo, first, headRows(t, ctx, pool, first), intakeStateReport(t, admin))
	})
	warns, updateErrors := durableLines(logs(), grantRefusesConfig), durableLines(logs(), updateStep)
	if len(warns) != 1 || len(updateErrors) != 1 {
		t.Fatalf("the intake logged %d refusal lines and %d update ERRORs, want one each: %v", len(warns), len(updateErrors), logs())
	}
	grants.requireRefusalNamed(t, warns[0])
}

// dispatchGrantServer is a NATS server whose Dispatch user (seed, public) holds the older grant of
// Dispatch: this build's (head, natsgrant.Dispatch) without plainCreate, the subject a consumer of
// several filter subjects is created and updated on, which a grant from before generation 3 lacks.
// admin is a client of the server's admin, which provisioned the stream.
type dispatchGrantServer struct {
	server       *testnats.Granted
	admin        *bus.Client
	head         natsgrant.Permissions
	plainCreate  string
	seed, public string
}

func startDispatchGrantServer(t *testing.T) *dispatchGrantServer {
	t.Helper()
	g := &dispatchGrantServer{
		head:        natsgrant.Dispatch("fallback-machine"),
		plainCreate: "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + bus.DispatchDeliveryDurable,
	}
	if !slices.Contains(g.head.Publish, g.plainCreate) {
		t.Fatalf("control: this build's Dispatch grant lacks %s, so the older grant is no narrower than it", g.plainCreate)
	}
	older := g.head
	older.Publish = slices.DeleteFunc(slices.Clone(g.head.Publish), func(subject string) bool { return subject == g.plainCreate })
	g.seed, g.public = testnkeys.User(t)
	g.server = testnats.StartGranted(t, g.user(older))
	adminEnv := testnats.SeedOnly("")
	bustest.ProvisionStream(t, []string{g.server.AdminURL}, testnatsstream.Settings{Environment: adminEnv})
	admin, err := bus.Connect([]string{g.server.AdminURL}, bus.WithEnvironment(adminEnv))
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, admin) })
	g.admin = admin
	return g
}

// user is the server's Dispatch user holding grant.
func (g *dispatchGrantServer) user(grant natsgrant.Permissions) testnats.GrantedUser {
	return testnats.GrantedUser{Public: g.public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

// startIntake runs a delivery intake on its own connection as the server's Dispatch user, with
// holdClock as its hold's clock, until the test ends.
func (g *dispatchGrantServer) startIntake(t *testing.T, ctx context.Context, pool *store.Pool, holdClock *clocktest.Fake) {
	t.Helper()
	natsClient, err := bus.Connect([]string{g.server.URL()}, bus.WithName(intakeConnectionName), bus.WithEnvironment(testnats.SeedOnly(g.seed)))
	if err != nil {
		t.Fatalf("connect the intake as Dispatch's user: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, natsClient) })
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.holdClock = holdClock
	startIntake(t, intake)
}

// requireRefusalNamed fails the test unless refusal, a grantRefusesConfig line, is a WARN whose
// error names the server's refusal of plainCreate.
func (g *dispatchGrantServer) requireRefusalNamed(t *testing.T, refusal map[string]any) {
	t.Helper()
	if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["error"]), `Permissions Violation for Publish to "`+g.plainCreate+`"`) {
		t.Fatalf("the refusal line is %v, want a WARN whose error names the refused subject %s", refusal, g.plainCreate)
	}
}

// durableLines are the records of records the delivery durable's intake logged with msg.
func durableLines(records []map[string]any, msg string) []map[string]any {
	var lines []map[string]any
	for _, record := range records {
		if record["name"] == bus.DispatchDeliveryDurable && record["msg"] == msg {
			lines = append(lines, record)
		}
	}
	return lines
}
