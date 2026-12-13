package legion

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
	"github.com/sjawhar/envoy/testnatsstream"
)

// allPublicMachineID is the machine id of the Dispatch user of the all-public hub.
const allPublicMachineID = "example-dispatch"

// TestDispatchStartsUnderTheGrantOfAnAllPublicHub: Dispatch starts unchanged on a hub whose
// Dispatch user holds the grant main gives it, natsgrant.Dispatch without the entries of the
// private state durable (mainsDispatchGrant), with no closing or private project: its delivery
// intakes and the Legion state intake's public durable bind and read as they did, and the private
// durable's refused take-over is logged once at WARN and tried again a minute later on the intake's
// clock, while the public durable keeps reading and the intake logs no ERROR; and the start's
// reconcile of the bucket envoy_private_projects, by a client of Dispatch's grant that connects by
// no nkey seed, which the hub refuses the bucket, with nothing closing, private or limited to
// write, returns with no error, creates and writes nothing and logs no refusal of its own. The
// rows run in order on one hub, one database and one set of intakes,
// as one Dispatch process would start on them.
func TestDispatchStartsUnderTheGrantOfAnAllPublicHub(t *testing.T) {
	hub := startAllPublicHub(t)

	t.Run("public_durables_read", func(t *testing.T) {
		rig := hub.rigOf(t)
		for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable} {
			rig.awaitBound(durable, "")
		}
		// One job event of GitHub's: the job intake acknowledges it on receipt, and the delivery
		// intake, whose filter takes every GitHub subject, acknowledges it unread (intakeKey).
		payload, err := json.Marshal(map[string]string{"kind": "job", "repo": "acme/widgets", "run_id": "500", "job_id": "9001"})
		if err != nil {
			t.Fatalf("encode the job event: %v", err)
		}
		if err := rig.publisher.Publish(contracts.Envelope{
			EventID: "all-public-job", Source: "github", SourceEventID: "all-public-job", TraceID: "all-public-job",
			Topic: contracts.GithubResourceSubject("acme", "widgets", "job", "9001"), Payload: string(payload), IssuedAt: time.Now().Unix(),
		}); err != nil {
			t.Fatalf("publish the job event: %v", err)
		}
		job := rig.lastStreamSeq()
		rig.awaitAcknowledgedOn(bus.DispatchDeliveryDurable, job)
		rig.awaitAcknowledgedOn(bus.DispatchJobDurable, job)

		// One state of PUB's daemon, after the take-over's starting read.
		hub.awaitStartingRead(t)
		rig.publish("PUB", change(11, "PUB-1", moved("phase", "implementing")))
		rig.awaitAcknowledgedOn(bus.DispatchLegionStateDurable, rig.lastStreamSeq())
		requireLastSeq(t, rig.database, "PUB", 11)
	})

	t.Run("private_durable_refused_and_retried", func(t *testing.T) {
		rig := hub.rigOf(t)
		refusal := hub.awaitRefusals(t, 1)[0]
		if refusal["level"] != "WARN" || refusal["step"] != "look up NATS consumer" ||
			!strings.Contains(fmt.Sprint(refusal["error"]), "CONSUMER.INFO."+bus.Stream+"."+bus.DispatchLegionStatePrivateDurable) {
			t.Fatalf("the private durable's refusal is %v, want a WARN naming the refused lookup of %s", refusal, bus.DispatchLegionStatePrivateDurable)
		}
		if _, err := rig.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStatePrivateDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("read %s on the hub: %v, want it absent: the grant refuses its create", bus.DispatchLegionStatePrivateDurable, err)
		}

		// The public durable reads on beside the refused one.
		hub.awaitStartingRead(t)
		rig.publish("PUB", change(12, "PUB-1", moved("phase", "testing")))
		rig.awaitAcknowledgedOn(bus.DispatchLegionStateDurable, rig.lastStreamSeq())
		requireLastSeq(t, rig.database, "PUB", 12)
		// The private durable's next attempt waits a minute on the intake's clock, so the take-over
		// asked nothing more of the hub meanwhile and logged nothing more.
		if refusals := hub.refusals(); len(refusals) != 1 {
			t.Fatalf("logged %d refusals %v before the intake's clock moved, want the first alone", len(refusals), refusals)
		}
		if refused := hub.awaitBusRefusals(t, 1); refused != 1 {
			t.Fatalf("the private durable's client logged %d refusals of the hub before the intake's clock moved, want 1", refused)
		}

		// The minute passes on the intake's clock: the next bind tries again, and is refused again.
		rig.clock.advance(time.Minute + time.Second)
		retried := hub.awaitRefusals(t, 2)[1]
		if retried["level"] != "WARN" || retried["step"] != "look up NATS consumer" {
			t.Fatalf("the retried refusal is %v, want a WARN naming the refused lookup", retried)
		}
		if refused := hub.awaitBusRefusals(t, 2); refused != 2 {
			t.Fatalf("the private durable's client logged %d refusals of the hub after one retry, want 2", refused)
		}

		rig.publish("PUB", change(13, "PUB-1", moved("phase", "reviewing")))
		rig.awaitAcknowledgedOn(bus.DispatchLegionStateDurable, rig.lastStreamSeq())
		requireLastSeq(t, rig.database, "PUB", 13)
		if phase := currentValues(t, rig.database, "PUB")["PUB-1/phase"]; phase != `"reviewing"` {
			t.Errorf("PUB-1's phase is %s, want \"reviewing\": the public durable reads every state", phase)
		}
		hub.requireNoIntakeError(t)
	})

	t.Run("reconcile_refused", func(t *testing.T) {
		rig := hub.rigOf(t)
		// The client connects as reconcileUser, by no seed: a client that connects by an nkey seed
		// asks the hub for no bucket (access.BusClient.ConnectsBySeed), so only this one's reconcile
		// reaches the hub and is refused.
		client, err := bus.Connect([]string{hub.reconcileURL}, bus.WithName(reconcileConnectionName), bus.WithEnvironment(testnats.SeedOnly("")))
		if err != nil {
			t.Fatalf("connect as Dispatch's password user: %v", err)
		}
		t.Cleanup(client.Close)
		if client.ConnectsBySeed() {
			t.Fatal("the reconcile's client reads as connecting by a seed, want a client that asks the hub for the bucket")
		}
		bucket := access.NewBucket(func(context.Context) (access.BusClient, error) { return privatebucket.NewClient(client), nil }, 1, rig.database.Pool)
		logged := len(hub.records(t))
		if err := access.ReconcilePrivateBucket(t.Context(), bucket); err != nil {
			t.Fatalf("the start's reconcile with no closing or private project and no limited member = %v, want no error", err)
		}
		if _, err := rig.publisher.JS().StreamInfo("KV_" + privatebucket.Bucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("the hub's stream of the bucket after the reconcile: %v, want none: the reconcile creates nothing", err)
		}
		// The reconcile asks the hub for the bucket, and the hub refuses it: the bus reports that
		// refusal on the reconcile's connection, naming the bucket's stream, as it reports the private
		// durable's ("envoy nats async error"), and the access package logs no line of its own.
		refusedBucket := func() bool {
			for _, record := range hub.records(t)[logged:] {
				if record["msg"] == "envoy nats async error" && record["name"] == reconcileConnectionName &&
					strings.Contains(fmt.Sprint(record["error"]), privatebucket.Bucket) {
					return true
				}
			}
			return false
		}
		rig.waitFor(10*time.Second, refusedBucket, func() string {
			return fmt.Sprintf("the reconcile's connection %s logged no refusal of the bucket %s, want the hub's: the reconcile asks the hub for it", reconcileConnectionName, privatebucket.Bucket)
		})
		for _, record := range hub.records(t)[logged:] {
			if record["msg"] != "envoy nats async error" && strings.Contains(fmt.Sprint(record), privatebucket.Bucket) {
				t.Errorf("the reconcile logged %v, want no line of its own: it writes nothing and logs no refusal", record)
			}
		}
		// Control: the hub refuses this user the bucket, as main's grant does.
		if _, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), privatebucket.Bucket); !errors.Is(err, bus.ErrPublishDenied) {
			t.Fatalf("open the bucket as Dispatch's user = %v, want the hub's refusal (bus.ErrPublishDenied)", err)
		}
	})
}

// reconcileConnectionName is the name of the connection the reconcile_refused row's bucket writes
// through, so its lines are told apart from the intakes'.
const reconcileConnectionName = "dispatch-private-bucket"

// reconcileUser is the name and the password of the all-public hub's password user, which holds
// Dispatch's grant as Dispatch's nkey user does and connects by no seed, so a bucket written
// through it asks the hub for the bucket (access.BusClient.ConnectsBySeed).
const reconcileUser = "dispatch-reconcile"

// allPublicHub is one Dispatch process's start on a hub whose Dispatch user holds the grant main
// gives it: the hub, the database, the delivery intakes and the Legion state intake, the rig the
// intake runs on, the log every line of the process goes to, the default logger's, and the hub's
// URL as reconcileUser.
type allPublicHub struct {
	rig          *intakeRig
	logs         *logtest.Buffer
	reconcileURL string
}

// startAllPublicHub starts a nats-server with JetStream whose users are Dispatch's nkey user and
// reconcileUser, each holding mainsDispatchGrant, and an operator's with every subject, which
// provisions the stream (bustest.ProvisionStream), since Dispatch owns none, publishes as the
// listeners do and reads the hub's durables (allPublicHubConfig); seeds PUB, a public project
// whose Legion setting names a daemon at state sequence 10; makes a logger over one
// buffer the default logger and the intake's, so the lines of the delivery intakes and of the held
// durables, which take the default logger as they are built, are read with the intake's own; and
// starts the delivery intakes and the Legion state intake on clients of Dispatch's nkey user, as
// cmd/dispatch starts them. It waits for the public durable's bind alone: the grant refuses the
// private durable's.
func startAllPublicHub(t *testing.T) *allPublicHub {
	t.Helper()
	changes := &rigChanges{}
	logs := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(signalledLog{logs: logs, changes: changes}, nil))
	logtest.SetDefault(t, logger.Handler())

	grant := mainsDispatchGrant(t, natsgrant.Dispatch(allPublicMachineID))
	dispatchSeed, dispatchKey := testnats.User(t)
	operatorSeed, operatorKey := testnats.User(t)
	_, uri := testnats.StartConfig(t, allPublicHubConfig(dispatchKey, operatorKey, grant), []string{"-js"}, false)
	reconcileURL, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the hub URL %q: %v", uri, err)
	}
	reconcileURL.User = url.UserPassword(reconcileUser, reconcileUser)

	database := storetest.Open(t)
	operator := testnats.SeedOnly(operatorSeed)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{Environment: operator})
	publisher, err := bus.Connect([]string{uri}, bus.WithEnvironment(operator))
	if err != nil {
		t.Fatalf("connect the operator: %v", err)
	}
	t.Cleanup(publisher.Close)
	daemon := newFakeDaemon(t, daemonState("PUB", 10, planning("PUB")))
	seedLegionProject(t, database, "PUB", daemon.URL)

	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	legionLeases, err := ReserveLeases(callers)
	if err != nil {
		t.Fatalf("reserve the Legion state intake's callers of the lease pool: %v", err)
	}
	deliveryLeases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the delivery intakes' callers of the lease pool: %v", err)
	}
	connect := func(name string) (*bus.Client, error) {
		return bus.Connect([]string{uri}, bus.WithName(name), bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))
	}

	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	ctx, cancel := context.WithCancel(context.Background())
	stopIntakes, err := delivery.StartIntakes(ctx, connect, database.Pool, deliveryLeases, testGitHubApp(t, github.URL),
		events.NewBroker(), nil, nil, delivery.NewAttributor(refs.Renames{}), nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the delivery intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stopIntakes()
	})

	rig := &intakeRig{
		t: t, database: database, publisher: publisher, leases: legionLeases, wake: make(chan struct{}, 1),
		clock: newIntakeClock(changes), logs: logs, logger: logger, changes: changes, connect: connect, run: rigRun, backs: map[*parkedHandBack]struct{}{},
	}
	rig.intake, rig.stop = rig.launch(rig.clock)
	rig.subject = rig.awaitBound(bus.DispatchLegionStateDurable, "")
	return &allPublicHub{rig: rig, logs: logs, reconcileURL: reconcileURL.String()}
}

// allPublicHubConfig is the all-public hub's configuration: JetStream, and its users, each held to
// its allow lists as testnats.GrantedUsersConfig holds one: Dispatch's nkey user and reconcileUser,
// a password user whose password is its name, each holding grant, and the operator's nkey user,
// holding every subject.
func allPublicHubConfig(dispatchKey, operatorKey string, grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	granted := fmt.Sprintf("permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } }", quoted(grant.Publish), quoted(grant.Subscribe))
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { nkey: %q, %s }
    { user: %q, password: %q, %s }
    { nkey: %q, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
  ]
}
`, dispatchKey, granted, reconcileUser, reconcileUser, granted, operatorKey)
}

// rigOf is the hub's rig for row t, so a row's waits fail the row itself.
func (h *allPublicHub) rigOf(t *testing.T) *intakeRig {
	h.rig.t = t
	return h.rig
}

// mainsDispatchGrant is grant, natsgrant.Dispatch's, without the entries of the private state
// durable (bus.DispatchLegionStatePrivateDurable): its consumer info, create and delete and its
// acknowledgements, the four DispatchDurables gave it. That is the grant main gives Dispatch's
// user, read from today's, so every other change to the grant reaches this hub as it reaches a
// hub rendered from main.
func mainsDispatchGrant(t *testing.T, grant natsgrant.Permissions) natsgrant.Permissions {
	t.Helper()
	names := func(subject string) bool {
		return slices.Contains(strings.Split(subject, "."), bus.DispatchLegionStatePrivateDurable)
	}
	var removed []string
	for _, subject := range grant.Publish {
		if names(subject) {
			removed = append(removed, subject)
		}
	}
	if len(removed) != 4 || slices.ContainsFunc(grant.Subscribe, names) {
		t.Fatalf("natsgrant.Dispatch names %s in %v and subscribes %v, want its four publish entries alone", bus.DispatchLegionStatePrivateDurable, removed, grant.Subscribe)
	}
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), names)
	return grant
}

// testGitHubApp is a GitHub App client signing with a key of the test's own and asking baseURL,
// which the delivery intakes need to start and which no message of this test makes them call.
func testGitHubApp(t *testing.T, baseURL string) *githubapp.Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the test App key: %v", err)
	}
	app, err := githubapp.New(&auth.AppConfig{
		ClientID: "Iv1.all-public",
		PEM:      string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	}, baseURL)
	if err != nil || app == nil {
		t.Fatalf("build the GitHub App client: %v", err)
	}
	return app
}

// awaitStartingRead waits for the take-over's good starting read of PUB's daemon, and leaves the
// intake's clock where it is: moving it would end the private durable's minute.
func (h *allPublicHub) awaitStartingRead(t *testing.T) {
	t.Helper()
	h.rig.awaitWholeReads(1)
	reads := readRecords(t, h.rig.database, "PUB")
	if len(reads) == 0 {
		t.Fatal("no whole read of PUB is recorded")
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
}

// records is every line the process logged, decoded.
func (h *allPublicHub) records(t *testing.T) []map[string]any {
	t.Helper()
	return logtest.JSONLines(t, h.logs.String())
}

// refusals is every line in which the private durable logged a refusal of its grant
// (delivery.RefusedDurableLine).
func (h *allPublicHub) refusals() []map[string]any {
	var refusals []map[string]any
	for line := range strings.Lines(h.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == delivery.RefusedDurableLine &&
			record["name"] == bus.DispatchLegionStatePrivateDurable {
			refusals = append(refusals, record)
		}
	}
	return refusals
}

// awaitRefusals waits up to 10 s for at least want refusals of the private durable, and answers
// every one logged by then.
func (h *allPublicHub) awaitRefusals(t *testing.T, want int) []map[string]any {
	t.Helper()
	var refusals []map[string]any
	h.rig.waitFor(10*time.Second, func() bool {
		refusals = h.refusals()
		return len(refusals) >= want
	}, func() string {
		return fmt.Sprintf("logged %d refusals of the private durable %v, want %d", len(refusals), refusals, want)
	})
	return refusals
}

// busRefusals is how many of the hub's refusals the private durable's client logged: the bus logs
// each refusal the server reports to a client, "envoy nats async error" naming the client's
// connection, which the refused take-over call draws. Its line is written off the callback
// goroutine, so it can trail the durable's own refusal line.
func (h *allPublicHub) busRefusals() int {
	refused := 0
	for line := range strings.Lines(h.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "envoy nats async error" &&
			strings.Contains(fmt.Sprint(record["name"]), privateIntakeConnectionName) {
			refused++
		}
	}
	return refused
}

// awaitBusRefusals waits up to 10 s for at least want bus refusals, and answers the count read.
func (h *allPublicHub) awaitBusRefusals(t *testing.T, want int) int {
	t.Helper()
	var refused int
	h.rig.waitFor(10*time.Second, func() bool {
		refused = h.busRefusals()
		return refused >= want
	}, func() string {
		return fmt.Sprintf("the private durable's client logged %d refusals of the hub, want %d", refused, want)
	})
	return refused
}

// requireNoIntakeError fails for each ERROR the Legion state intake logged, its own lines and its
// two durables'.
func (h *allPublicHub) requireNoIntakeError(t *testing.T) {
	t.Helper()
	durables := []string{bus.DispatchLegionStateDurable, bus.DispatchLegionStatePrivateDurable}
	for _, record := range h.records(t) {
		message, _ := record["msg"].(string)
		name, _ := record["name"].(string)
		if record["level"] == "ERROR" && (strings.HasPrefix(message, "legion intake: ") || slices.Contains(durables, name)) {
			t.Errorf("the Legion state intake logged an ERROR: %v", record)
		}
	}
}
