//go:build natslive

// Package replay replays the delivery-promise model of tests/models/delivery-promise against each
// fan-out prototype: each trace's every action becomes the arm's operation (actions), and after
// each state the model's fanout record and each mailbox's copies are compared with the arm's
// (compare). A trace fails at its first state whose comparison differs.
package replay_test

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) {
	if os.Getenv(modelreplay.TraceCacheEnv) != "" {
		os.Exit(testwait.Run(m))
	}
	// Direct go test runs need the same source-keyed cache that the model runner supplies,
	// otherwise the second arm generates every module again.
	cache, err := os.MkdirTemp("", "fanout-replay-traces-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create the replay trace cache:", err)
		os.Exit(1)
	}
	if err := os.Setenv(modelreplay.TraceCacheEnv, cache); err != nil {
		_ = os.RemoveAll(cache)
		fmt.Fprintln(os.Stderr, "set the replay trace cache:", err)
		os.Exit(1)
	}
	code := testwait.Run(m)
	if err := os.RemoveAll(cache); err != nil {
		fmt.Fprintln(os.Stderr, "remove the replay trace cache:", err)
		code = 1
	}
	os.Exit(code)
}

const model = "tests/models/delivery-promise/delivery_promise.qnt"

const seed = "0x51a7"

// traceModules are the model's trace modules, each of which starts from one profile and stops once
// a settled session holds a message with its outcome.
var traceModules = []string{"deliveredTrace", "retentionTrace", "storeLossTrace", "contextRetiredTrace", "repositoryWithheldTrace", "restartTrace", "forcedRestartTrace"}

// rowModules maps the main module of each delivery-promise row that supplies replay traces to its
// file. deliveryPromise samples the profiles without a restore; notificationsRestoreAuthorityRow
// samples the repository authority's restore; each other entry samples one restore split. The
// split-halves row checks the guards themselves and supplies no fan-out replay traces.
var rowModules = map[string]string{
	"deliveryPromise":                                                                   model,
	"notificationsRestoreAuthorityRow":                                                  "tests/models/delivery-promise/rows/notificationsRestoreAuthorityRow.qnt",
	"restoreStreamsDirectUnregisteredRow":                                               "tests/models/delivery-promise/rows/restoreStreamsDirectUnregisteredRow.qnt",
	"restoreStreamsDirectRegisteredK0RecordsKeptRow":                                    "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK0RecordsKeptRow.qnt",
	"restoreStreamsDirectRegisteredK0RecordsLostRow":                                    "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK0RecordsLostRow.qnt",
	"restoreStreamsDirectRegisteredK1RecordsKeptBeforePublishRow":                       "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK1RecordsKeptBeforePublishRow.qnt",
	"restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTickRow":              "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTickRow.qnt",
	"restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTickRow":               "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTickRow.qnt",
	"restoreStreamsDirectRegisteredK1RecordsLostRow":                                    "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK1RecordsLostRow.qnt",
	"restoreStreamsDirectRegisteredK2Row":                                               "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK2Row.qnt",
	"restoreStreamsDirectRegisteredK3UpRecordsLostBeforeTickRow":                        "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK3UpRecordsLostBeforeTickRow.qnt",
	"restoreStreamsDirectRegisteredK3UpRecordsLostAfterTickRow":                         "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK3UpRecordsLostAfterTickRow.qnt",
	"restoreStreamsDirectRegisteredK3UpRecordsKeptBeforePublishRow":                     "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK3UpRecordsKeptBeforePublishRow.qnt",
	"restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishBeforeTickRow":            "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishBeforeTickRow.qnt",
	"restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishAfterTickRow":             "tests/models/delivery-promise/rows/restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishAfterTickRow.qnt",
	"restoreStreamsTopicK0RecordsKeptRow":                                               "tests/models/delivery-promise/rows/restoreStreamsTopicK0RecordsKeptRow.qnt",
	"restoreStreamsTopicK0RecordsLostRow":                                               "tests/models/delivery-promise/rows/restoreStreamsTopicK0RecordsLostRow.qnt",
	"restoreStreamsTopicK1RecordsKeptRow":                                               "tests/models/delivery-promise/rows/restoreStreamsTopicK1RecordsKeptRow.qnt",
	"restoreStreamsTopicK1RecordsLostRow":                                               "tests/models/delivery-promise/rows/restoreStreamsTopicK1RecordsLostRow.qnt",
	"restoreStreamsTopicK2Row":                                                          "tests/models/delivery-promise/rows/restoreStreamsTopicK2Row.qnt",
	"restoreStreamsTopicK3UpRow":                                                        "tests/models/delivery-promise/rows/restoreStreamsTopicK3UpRow.qnt",
	"restoreFanoutRow":                                                                  "tests/models/delivery-promise/rows/restoreFanoutRow.qnt",
	"notificationsRestoreDirectUnregisteredRow":                                         "tests/models/delivery-promise/rows/notificationsRestoreDirectUnregisteredRow.qnt",
	"notificationsRestoreDirectRegisteredRecordsKeptRow":                                "tests/models/delivery-promise/rows/notificationsRestoreDirectRegisteredRecordsKeptRow.qnt",
	"notificationsRestoreDirectRegisteredRecordsLostBeforePublishRow":                   "tests/models/delivery-promise/rows/notificationsRestoreDirectRegisteredRecordsLostBeforePublishRow.qnt",
	"notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTickRow":          "tests/models/delivery-promise/rows/notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTickRow.qnt",
	"notificationsRestoreDirectRegisteredRecordsLostAfterPublishAfterTickRow":           "tests/models/delivery-promise/rows/notificationsRestoreDirectRegisteredRecordsLostAfterPublishAfterTickRow.qnt",
	"notificationsRestoreTopicUnregisteredRow":                                          "tests/models/delivery-promise/rows/notificationsRestoreTopicUnregisteredRow.qnt",
	"notificationsRestoreTopicRegisteredRow":                                            "tests/models/delivery-promise/rows/notificationsRestoreTopicRegisteredRow.qnt",
	"restartRestoreDirectKeptUnregisteredRow":                                           "tests/models/delivery-promise/rows/restartRestoreDirectKeptUnregisteredRow.qnt",
	"restartRestoreDirectKeptRegisteredRecordsKeptBeforePublishRow":                     "tests/models/delivery-promise/rows/restartRestoreDirectKeptRegisteredRecordsKeptBeforePublishRow.qnt",
	"restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishBeforeTickRow":            "tests/models/delivery-promise/rows/restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishBeforeTickRow.qnt",
	"restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishAfterTickRow":             "tests/models/delivery-promise/rows/restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishAfterTickRow.qnt",
	"restartRestoreDirectKeptRegisteredRecordsLostRow":                                  "tests/models/delivery-promise/rows/restartRestoreDirectKeptRegisteredRecordsLostRow.qnt",
	"restartRestoreDirectOlderUnregisteredK0Row":                                        "tests/models/delivery-promise/rows/restartRestoreDirectOlderUnregisteredK0Row.qnt",
	"restartRestoreDirectOlderUnregisteredK1Row":                                        "tests/models/delivery-promise/rows/restartRestoreDirectOlderUnregisteredK1Row.qnt",
	"restartRestoreDirectOlderUnregisteredK2Row":                                        "tests/models/delivery-promise/rows/restartRestoreDirectOlderUnregisteredK2Row.qnt",
	"restartRestoreDirectOlderUnregisteredK3UpRow":                                      "tests/models/delivery-promise/rows/restartRestoreDirectOlderUnregisteredK3UpRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyLostK0Row":                                  "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyLostK0Row.qnt",
	"restartRestoreDirectOlderRegisteredCopyLostK1Row":                                  "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyLostK1Row.qnt",
	"restartRestoreDirectOlderRegisteredCopyLostK2UpRow":                                "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyLostK2UpRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK0RecordsLostRow":                       "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK0RecordsLostRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptBeforePublishRow":          "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptBeforePublishRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptAfterPublishRow":           "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptAfterPublishRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK1RecordsLostRow":                       "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK1RecordsLostRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptBeforePublishRow":          "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptBeforePublishRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishBeforeTickRow": "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishBeforeTickRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishAfterTickRow":  "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishAfterTickRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK3UpRow":                                "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK3UpRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptBeforePublishRow":          "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptBeforePublishRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptAfterPublishRow":           "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptAfterPublishRow.qnt",
	"restartRestoreDirectOlderRegisteredCopyKeptK2RecordsLostRow":                       "tests/models/delivery-promise/rows/restartRestoreDirectOlderRegisteredCopyKeptK2RecordsLostRow.qnt",
	"restartRestoreTopicKeptK0Row":                                                      "tests/models/delivery-promise/rows/restartRestoreTopicKeptK0Row.qnt",
	"restartRestoreTopicKeptK1Row":                                                      "tests/models/delivery-promise/rows/restartRestoreTopicKeptK1Row.qnt",
	"restartRestoreTopicKeptK2Row":                                                      "tests/models/delivery-promise/rows/restartRestoreTopicKeptK2Row.qnt",
	"restartRestoreTopicKeptK3UpRow":                                                    "tests/models/delivery-promise/rows/restartRestoreTopicKeptK3UpRow.qnt",
	"restartRestoreTopicOlderCopyLostK0Row":                                             "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyLostK0Row.qnt",
	"restartRestoreTopicOlderCopyLostK1Row":                                             "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyLostK1Row.qnt",
	"restartRestoreTopicOlderCopyLostK2UpRow":                                           "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyLostK2UpRow.qnt",
	"restartRestoreTopicOlderCopyKeptK0RecordsKeptRow":                                  "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK0RecordsKeptRow.qnt",
	"restartRestoreTopicOlderCopyKeptK0RecordsLostRow":                                  "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK0RecordsLostRow.qnt",
	"restartRestoreTopicOlderCopyKeptK2Row":                                             "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK2Row.qnt",
	"restartRestoreTopicOlderCopyKeptK3UpRow":                                           "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK3UpRow.qnt",
	"restartRestoreTopicOlderCopyKeptK1RecordsKeptBeforePublishRow":                     "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK1RecordsKeptBeforePublishRow.qnt",
	"restartRestoreTopicOlderCopyKeptK1RecordsKeptAfterPublishRow":                      "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK1RecordsKeptAfterPublishRow.qnt",
	"restartRestoreTopicOlderCopyKeptK1RecordsLostRow":                                  "tests/models/delivery-promise/rows/restartRestoreTopicOlderCopyKeptK1RecordsLostRow.qnt",
	"restartFanoutRestoreDirectUnregisteredRow":                                         "tests/models/delivery-promise/rows/restartFanoutRestoreDirectUnregisteredRow.qnt",
	"restartFanoutRestoreDirectRegisteredRow":                                           "tests/models/delivery-promise/rows/restartFanoutRestoreDirectRegisteredRow.qnt",
	"restartFanoutRestoreTopicUnregisteredRow":                                          "tests/models/delivery-promise/rows/restartFanoutRestoreTopicUnregisteredRow.qnt",
	"restartFanoutRestoreTopicRegisteredRow":                                            "tests/models/delivery-promise/rows/restartFanoutRestoreTopicRegisteredRow.qnt",
}

// perProfile is how many sampled traces each profile replays: the ci depth's replays share the
// model's ci limit, and deep samples more.
func perProfile() int {
	if os.Getenv("MODELS_DEPTH") == "deep" {
		return 8
	}
	return 2
}

// traces are the traces module gives the replay: one of a trace module, and perProfile sampled
// traces of a row module for each of its profiles, the first of each profile among those sampled.
func traces(t *testing.T, module string) []modelreplay.Trace {
	t.Helper()
	if directory := os.Getenv("ENVOY_REPLAY_RETAINED_TRACES"); directory != "" {
		return retainedDiagnosticTraces(t, module, directory)
	}
	quint := modelreplay.Quint(t)
	for _, name := range traceModules {
		if name == module {
			return quint.Run(t, modelreplay.RunOptions{Main: model, Module: module, Seed: seed, Traces: 1, Samples: 300, Steps: 60})
		}
	}
	if module != "deliveryPromise" {
		return quint.Run(t, modelreplay.RunOptions{Main: rowModules[module], Module: module, Seed: seed, Traces: perProfile(), Samples: perProfile(), Steps: 40})
	}
	sampled := quint.Run(t, modelreplay.RunOptions{Main: rowModules[module], Module: module, Seed: seed, Traces: 60 * perProfile(), Samples: 60 * perProfile(), Steps: 40})
	taken := map[string]int{}
	var out []modelreplay.Trace
	for _, trace := range sampled {
		first, err := decodeState(trace.States[0])
		if err != nil {
			t.Fatalf("%s: %v", trace.Name, err)
		}
		if taken[first.profile] < perProfile() {
			taken[first.profile]++
			out = append(out, trace)
		}
	}
	for _, p := range []string{"window", "takeover", "move", "authority", "absence"} {
		if taken[p] < perProfile() {
			t.Fatalf("the %d sampled traces hold %d of profile %s, want %d", len(sampled), taken[p], p, perProfile())
		}
	}
	return out
}

func TestTheScanArmAgreesWithTheDeliveryPromiseModel(t *testing.T) {
	replayAll(t, "scan")
}

func TestTheRouterArmAgreesWithTheDeliveryPromiseModel(t *testing.T) {
	replayAll(t, "router")
}

func TestARestoredOldFenceAgreesWithTheRestartTrace(t *testing.T) {
	all := traces(t, "restartTrace")
	for _, kind := range []string{"scan", "router"} {
		t.Run(kind, func(t *testing.T) {
			rigs := newRigs(t, durableOf(kind))
			for _, trace := range all {
				replayStates(t, kind, trace.Name, traceStates(t, trace), rigs.take(t), nil)
			}
		})
	}
}

// A restart whose acquisition's first read of the partition's state decides nothing, as a direct
// get a follower answers before it applied the witness makes it (store.ErrUndecided), reads it
// again a retry interval later, and the restart's activation, which joins that read, completes:
// the arm agrees with the restart trace.
func TestARestartWhoseStateReadDecidesNothingAgreesWithTheRestartTrace(t *testing.T) {
	all := traces(t, "restartTrace")
	for _, kind := range []string{"scan", "router"} {
		t.Run(kind, func(t *testing.T) {
			rigs := newRigs(t, durableOf(kind))
			for _, trace := range all {
				states := traceStates(t, trace)
				i := slices.IndexFunc(states, func(st modelState) bool { return st.action == "restartOwner" })
				if i < 0 {
					t.Fatalf("%s holds no restart", trace.Name)
				}
				restarted := states[i].fanout.ownerTerm
				var undecided *testnats.ReplacedAnswers
				replayStates(t, kind, trace.Name, states, rigs.take(t), func(term int, proxy *testnats.Proxy) {
					if term == restarted {
						undecided = proxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET."+fanouttest.StateStream, `"multi_last"`, 1)
					}
				})
				fanouttest.RequireReplaced(t, fmt.Sprintf("the first multi_last read of model term %d's acquisition", restarted), undecided)
			}
		})
	}
}

// latePassAnswer is how long a test holds the answer to a restarted routed owner's pass record:
// past what the replay takes from the end of a restart to the hold of the restore after it, its
// snapshots and its comparison.
const latePassAnswer = 3 * time.Second

// A restarted routed owner passes at its run's first turn, a pass the model's restart does not
// take, and a hold that cuts a write of a pass in flight stops the owner. With that pass's record
// answered late, the restore the model takes right after the restart still meets no pass in
// flight, as the model's restore meets none, and the owner recovers in place: the router arm
// agrees with each trace of the restartRestoreDirectKept split rows whose restore follows its restart.
func TestARoutedRestartWhoseFirstPassIsAnsweredLateAgreesWithTheRestoreAfterIt(t *testing.T) {
	rigs := newRigs(t, durableOf("router"))
	replayed := 0
	for _, module := range slices.Sorted(maps.Keys(rowModules)) {
		if !strings.HasPrefix(module, "restartRestoreDirectKept") {
			continue
		}
		for _, trace := range traces(t, module) {
			states := traceStates(t, trace)
			i := slices.IndexFunc(states, func(st modelState) bool { return st.action == "restartOwner" })
			if i < 0 || i+1 == len(states) || states[i+1].action != "restore" {
				continue
			}
			restarted := states[i].fanout.ownerTerm
			var late *testnats.LostAnswers
			replayStates(t, "router", trace.Name, states, rigs.take(t), func(term int, proxy *testnats.Proxy) {
				if term == restarted {
					late = proxy.SlowAnswers(native.AuthorityPassSubject, `"control_stream_id"`, 1, latePassAnswer)
				}
			})
			select {
			case <-late.Lost():
			default:
				t.Fatalf("%s/%s: the proxy held no answer to the pass record of model term %d's first turn", module, trace.Name, restarted)
			}
			replayed++
		}
	}
	if replayed == 0 {
		t.Fatal("no trace of the restartRestoreDirectKept split rows takes its restore right after its restart")
	}
}

// Each trace owns its connections and clocks, and a rig no other trace holds while it runs. Go's
// -parallel bounds generation and replays together, so the arm's test starts at most that many
// rigs; neither a slow freshness epoch nor a cluster start orders another trace.
func replayAll(t *testing.T, kind string) {
	if os.Getenv("ENVOY_REPLAY_RETAINED_TRACES") != "" && kind != "router" {
		t.Fatal("retained router diagnostics require the router arm")
	}
	start := time.Now()
	modules := append(slices.Sorted(maps.Keys(rowModules)), traceModules...)
	rigs := newRigs(t, durableOf(kind))
	var ran atomic.Int64
	t.Cleanup(func() {
		t.Logf("replayed %d traces against the %s arm in %s", ran.Load(), kind, time.Since(start).Round(time.Millisecond))
	})
	for _, module := range modules {
		t.Run(module, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			all := traces(t, module)
			t.Logf("loaded %d traces of %s in %s", len(all), module, time.Since(began).Round(time.Millisecond))
			for i, trace := range all {
				if os.Getenv("ENVOY_REPLAY_RETAINED_TRACES") != "" {
					i = retainedRouterInput(t, module).index
				}
				t.Run(strconv.Itoa(i)+"_"+trace.Name, func(t *testing.T) {
					t.Parallel()
					states := traceStates(t, trace)
					ran.Add(1)
					began := time.Now()
					replayStates(t, kind, trace.Name, states, rigs.take(t), nil)
					t.Logf("replayed %d states of %s in %s", len(states), trace.Name, time.Since(began).Round(time.Millisecond))
				})
			}
		})
	}
}

// durableOf is the durable on ENVOY_NOTIFICATIONS of the arm of kind, as provisioning makes it.
func durableOf(kind string) jetstream.ConsumerConfig {
	if kind == "router" {
		return router.ConsumerConfig()
	}
	return scan.ConsumerConfig(0)
}

// position is a record of ENVOY_NOTIFICATIONS: its stream's identity and its sequence there.
type position struct {
	identity string
	seq      uint64
}

// replay is one trace's replay against an arm.
type replay struct {
	t       *testing.T
	w       *world
	arm     arm
	kind    string
	name    string
	profile string
	trace   []modelState
	// records are the arm's record that stands for each record of the model's stream, by the
	// model's position less one; links are the restores of ENVOY_NOTIFICATIONS the replay made.
	records []position
	links   []listenerwire.RecoveryLink
	// baseline are the mailbox messages the setup stored before the trace's first state, and
	// expired the mailbox messages expire deleted.
	baseline, expired map[uint64]bool
	// terms is the model term of each arm term, and orev the owner key's revision each model term's
	// process conditions its state batches on; retired are the model terms a restart replaced.
	terms   map[uint64]int
	orev    map[int]uint64
	retired map[int]bool
	// rebuilding is each model term whose owner runs a rebuild the replay steps.
	rebuilding map[int]bool
	// absorbed is set while the router arm's owner has run, within its own run, a rebuild the model
	// is still stepping: the comparison waits for the model's rebuild to end.
	absorbed bool
	// mailboxSnaps, notificationSnaps and stateSnaps are snapshots of ENVOY_MAILBOXES by the model's
	// count of mailbox messages, of ENVOY_NOTIFICATIONS by the model's count of records and of
	// envoy_fanout's stream by the model's checkpoint, taken in the restore profile before its
	// restore.
	mailboxSnaps                  map[int]mailboxSnap
	notificationSnaps, stateSnaps map[int]testnats.StreamSnapshot
	// restartedMailboxSnaps and restartedNotificationSnaps are snapshots of ENVOY_MAILBOXES and
	// ENVOY_NOTIFICATIONS taken after a restart installed its fences, by the model's count of
	// mailbox messages and of records: a restore of exactly that count keeps the restart's fence
	// (promise's restore keeps each fence at or below its count).
	restartedMailboxSnaps      map[int]mailboxSnap
	restartedNotificationSnaps map[int]testnats.StreamSnapshot
	// epoch is the stored time of the first record of the authority profile's current epoch.
	epoch time.Time
	// copied is the newest model record whose copy step an owner of the arm has completed so far:
	// an owner's settled source moves back to its rebuild's start at a recovery, while the model's
	// set of copied records never shrinks.
	copied int
	// floor is the arm's acknowledgement floor the last comparison read.
	floor uint64
	// unrouted are the model records the router arm may acknowledge without any owner
	// (unroutedSources).
	unrouted map[int]bool
	// excused are the model mailbox messages the comparison excused (excuse), by their
	// position, each logged once.
	excused map[int]bool
	// deposed are the model terms whose stopped process the comparison took as the model's active
	// one (deposedAgree), each logged once.
	deposed map[int]bool
	// copies are the arm's copy in ENVOY_CONTROL of each model copy, by its index there.
	// controlFloor and passFloor are the last sequences of ENVOY_CONTROL and ENVOY_NOTIFICATIONS at
	// the end of the setup, at or below which the comparison weighs no copy or pass, and
	// firstIdentity is ENVOY_NOTIFICATIONS' identity then, the model's identity 1.
	copies                  []uint64
	controlFloor, passFloor uint64
	firstIdentity           string
	// turnPass are the router arm's copies and passes of a routed owner's turn that the comparison
	// left out (turnPassLinks), each logged once.
	turnPass     map[streamSeq]bool
	initialPoint *initializationPoint
	pointSeen    map[string]uint64
}

// streamSeq is a message of a stream, by the stream's name and the message's sequence.
type streamSeq struct {
	stream string
	seq    uint64
}

type initializationPoint struct {
	key, mailboxes string
	source         position
	covered        uint64
	minute         int64
}

// traceStates are trace's states as the replay reads them.
func traceStates(t *testing.T, trace modelreplay.Trace) []modelState {
	states := make([]modelState, 0, len(trace.States))
	for _, s := range trace.States {
		st, err := decodeState(s)
		if err != nil {
			t.Fatalf("%s state %d: %v", trace.Name, s.Index, err)
		}
		states = append(states, st)
	}
	return states
}

// replayStates replays the trace name's states against the arm of kind, on rg, with fault, where
// it is not nil, armed on each model term's storage proxy as its acquisition connects (world.fault).
func replayStates(t *testing.T, kind, name string, states []modelState, rg *rig, fault func(term int, proxy *testnats.Proxy)) {
	replayStatesObserved(t, kind, name, states, len(states)-1, rg, fault, nil)
}

func replayStatesObserved(t *testing.T, kind, name string, states []modelState, through int, rg *rig, fault func(term int, proxy *testnats.Proxy), observe func(*replay, modelState)) {
	if states[0].action != "init" {
		t.Fatalf("%s starts with %s, not init", name, states[0].action)
	}
	started := time.Now()
	w := startWorld(t, rg, durableOf(kind))
	w.fault = fault
	t.Logf("made the trace's stores in %s", time.Since(started).Round(time.Millisecond))
	r := &replay{
		t: t, w: w, kind: kind, name: name, profile: states[0].profile, trace: states,
		baseline: map[uint64]bool{}, expired: map[uint64]bool{}, terms: map[uint64]int{}, orev: map[int]uint64{},
		retired: map[int]bool{}, rebuilding: map[int]bool{}, mailboxSnaps: map[int]mailboxSnap{},
		notificationSnaps: map[int]testnats.StreamSnapshot{}, stateSnaps: map[int]testnats.StreamSnapshot{},
		restartedMailboxSnaps: map[int]mailboxSnap{}, restartedNotificationSnaps: map[int]testnats.StreamSnapshot{},
		unrouted: unroutedSources(kind, states), excused: map[int]bool{}, deposed: map[int]bool{}, turnPass: map[streamSeq]bool{},
	}
	if kind == "router" {
		r.arm = newRouterArm(w)
	} else {
		r.arm = newScanArm(w)
	}
	if kind == "router" && os.Getenv("ENVOY_REPLAY_RETAINED_TRACES") != "" {
		w.retained = newRetainedRouterDiagnostic(r)
	}
	started = time.Now()
	r.setup()
	t.Logf("set up profile %s in %s", r.profile, time.Since(started).Round(time.Millisecond))
	if diff := r.compare(states[0]); diff != "" {
		t.Fatalf("%s: the arm's state after the setup differs from the model's initial state of profile %s:\n%s", name, r.profile, diff)
	}
	for i := 1; i < len(states) && i <= through; i++ {
		before, after := states[i-1], states[i]
		started = time.Now()
		row, ok := actions[after.action]
		if !ok {
			t.Fatalf("%s state %d: the model's action %s has no replay row", name, after.index, after.action)
		}
		if w.retained != nil {
			w.retained.state = after
			if retainedRouterBoundary(before, after) {
				w.retained.capture(r, "before_action")
			}
			w.retained.phase = "action"
		}
		if err := row.apply(r, before, after); err != nil {
			if w.retained != nil {
				w.retained.capture(r, "action_error")
			}
			t.Fatalf("%s state %d (%s, picks %v): the arm's operation failed: %v", name, after.index, after.action, after.picks, err)
		}
		r.snapshotAfter(after)
		r.auditPoints()
		if observe != nil {
			observe(r, after)
		}
		if w.retained != nil && retainedRouterBoundary(before, after) {
			w.retained.capture(r, "before_comparison")
		}
		if diff := r.compare(after); diff != "" {
			if w.retained != nil {
				w.retained.capture(r, "first_mismatch")
			}
			t.Fatalf("%s state %d (%s, picks %v): the arm's state differs from the model's:\n%s", name, after.index, after.action, after.picks, diff)
		}
		if w.retained != nil && retainedRouterBoundary(before, after) {
			w.retained.capture(r, "after_comparison")
		}
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Logf("state %d (%s) took %s", after.index, after.action, elapsed.Round(time.Millisecond))
		}
	}
}

// initialTopics are the topics the model's contexts follow at the start of profile, by context
// (promise's initialTopics): a context with none is not registered at the start.
func initialTopics(profile, c string) []string {
	switch {
	case profile == "window" && c != "N":
		return []string{"A"}
	case authorityProfile(profile) && c == "R":
		return []string{"G"}
	case profile != "window" && !authorityProfile(profile) && c == "O":
		return []string{"A"}
	}
	return nil
}

// restoreProfile reports whether profile starts after O handled two direct messages and takes one
// restore (promise's restoreProfile).
func restoreProfile(profile string) bool {
	switch profile {
	case "restore", "notificationsRestore", "restartRestore", "restartFanoutRestore":
		return true
	}
	return false
}

// authorityProfile reports whether profile has partition 0's repository authority, R following
// the repository topic G (promise's authorityProfile).
func authorityProfile(profile string) bool {
	return profile == "authority" || profile == "notificationsRestoreAuthority"
}

// takesRestore reports whether profile takes a restore, for which the replay takes its snapshots
// before it: a restore profile, or the repository authority's restore of ENVOY_NOTIFICATIONS.
func takesRestore(profile string) bool {
	return restoreProfile(profile) || profile == "notificationsRestoreAuthority"
}

// setup brings the arm to the model's initial state of the first state's profile: each context the
// profile registers at the start registered as catch-up commits it, model term 1's owner acquired
// in every step and its sources so far decided and committed; for an authority profile a pass of
// the authority writer that makes the repository's set in force, stored a freshness window before
// the trace; for a profile that takes a restore the snapshots it takes, and for a restore profile
// the two direct messages O handled before them; for the absence profile the owner's first check
// of absence, which starts the absence clocks. The mailbox messages the setup stored for none of
// these are the baseline the comparison leaves out, and so are the copies and passes it stored.
func (r *replay) setup() {
	t := r.t
	var registration uint64
	for _, c := range modelContexts {
		if topics := initialTopics(r.profile, c); len(topics) > 0 {
			registration = max(registration, r.w.register(c, topics))
		}
	}
	if ra, ok := r.arm.(*routerArm); ok {
		if err := ra.activateRouter(); err != nil {
			t.Fatalf("activate the router: %v", err)
		}
	}
	r.must("acquire model term 1's owner", r.acquire(1))
	if restoreProfile(r.profile) {
		r.initializeRecoveryPoint(registration)
	} else {
		r.must("decide the setup's sources", r.settleAll(1))
	}
	if authorityProfile(r.profile) {
		if sa, ok := r.arm.(*scanArm); ok {
			r.must("run the setup's authority pass", sa.pass(1))
		}
		pass := r.w.awaitPass("the setup's authority pass", 0)
		r.must("decide the setup's pass", r.settleAll(1))
		waitPast(pass.Time, freshnessWindow+time.Second)
	}
	if r.profile == "absence" {
		// A registration starts its absence clock at its stored time, and a routed owner checks
		// absence only at its run's interval, which is past the limit: the setup leaves the router
		// owner's clock unmoved.
		if _, ok := r.arm.(*routerArm); !ok {
			r.must("check absence once at the owner's clock", r.arm.checkAbsence(1))
		}
		r.must("decide the setup's sources", r.settleAll(1))
		if requests := r.w.messagesOn(bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
			t.Fatalf("the setup stored retirement requests before the model began: %+v", requests)
		}
	}
	if restoreProfile(r.profile) {
		r.addBaseline()
		r.snapshotAt(0, 0, 0)
		if r.auditPoints() {
			t.Fatal("the setup stored a recovery point after B before snapshot0")
		}
		if point := r.initialPoint; point.covered > r.w.streamLast(native.MailboxStream) {
			t.Fatalf("initialization point %s covers %d, beyond snapshot0's mailbox tail", point.key, point.covered)
		}
		for i := 1; i <= 2; i++ {
			r.records = append(r.records, position{r.w.identity(bus.Stream), r.w.publish("D")})
			r.must("decide a direct message O handled before the trace", r.settleAll(1))
			r.snapshotAt(i, i, i)
			if r.auditPoints() {
				t.Fatalf("the setup stored a recovery point after B while committing D%d", i)
			}
		}
	}
	r.addBaseline()
	r.firstIdentity = r.identity()
	r.controlFloor, r.passFloor = r.w.streamLast(topology.ControlStream), r.w.streamLast(bus.Stream)
	if takesRestore(r.profile) && !restoreProfile(r.profile) {
		r.snapshotAt(0, 0, 0)
	}
}

// addBaseline adds each mailbox message of a model context that stands for no model mailbox
// message to the baseline.
func (r *replay) addBaseline() {
	for _, c := range modelContexts {
		for _, m := range r.w.mailbox(c) {
			if !r.isRecordedItem(m.seq) {
				r.baseline[m.seq] = true
			}
		}
	}
}

// isRecordedItem reports whether the mailbox message at seq stands for a model mailbox message the
// setup made: in the restore profile, O's copies of the two direct messages it handled.
func (r *replay) isRecordedItem(seq uint64) bool {
	for _, m := range r.mailboxSnaps {
		for _, s := range m.seqs {
			if s == seq {
				return true
			}
		}
	}
	return false
}

func (r *replay) must(what string, err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

// acquire acquires model term's owner in every step, as an activation does.
func (r *replay) acquire(term int) error {
	if err := r.arm.contend(term); err != nil {
		return err
	}
	r.terms[r.arm.armTerm(term)] = term
	for _, step := range []func(int) error{r.arm.installCopyFence, r.arm.installMailboxFence} {
		if err := step(term); err != nil {
			return err
		}
	}
	return r.activateOwner(term)
}

// activateOwner takes term's acquisition's last step, its rebuild and its start, and records the
// owner key's revision its state batches are conditional on.
func (r *replay) activateOwner(term int) error {
	if err := r.arm.activate(term); err != nil {
		return err
	}
	for {
		done, err := r.arm.rebuildStep(term)
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	if err := r.arm.start(term); err != nil {
		return err
	}
	r.orev[term] = r.ownerRevision()
	return nil
}

// settleAll has term's owner decide every source ENVOY_NOTIFICATIONS holds and commits.
func (r *replay) settleAll(term int) error {
	for {
		last := r.w.streamLast(bus.Stream)
		if err := r.arm.copyThrough(term, last); err != nil {
			return err
		}
		if err := r.arm.commit(term); err != nil {
			return err
		}
		if r.w.streamLast(bus.Stream) == last {
			return nil
		}
	}
}

func (r *replay) initializeRecoveryPoint(registration uint64) {
	r.t.Helper()
	var at time.Time
	switch a := r.arm.(type) {
	case *routerArm:
		for {
			last := r.w.streamLast(bus.Stream)
			r.must("decide the setup's sources", a.copyThrough(1, last))
			if r.w.streamLast(bus.Stream) != last {
				r.must("commit the setup's sources", a.commit(1))
				continue
			}
			before, revision := r.w.checkpoint()
			if before.SourceSeq >= last {
				r.t.Fatalf("the B commit would not advance the checkpoint at %d through setup source %d", before.SourceSeq, last)
			}
			at = a.clocks[1].Now().Truncate(time.Minute).Add(time.Minute)
			a.advance(1, at.Sub(a.clocks[1].Now()))
			r.w.clockFloor = a.clocks[1].Now()
			r.must("commit the setup's B checkpoint", a.commit(1))
			checkpoint, committed := r.w.checkpoint()
			if committed <= revision || checkpoint.SourceSeq != last || r.w.streamLast(bus.Stream) != last {
				r.t.Fatalf("the B commit did not close the setup: before=%+v after=%+v revisions=%d/%d source_tail=%d, want %d",
					before, checkpoint, revision, committed, r.w.streamLast(bus.Stream), last)
			}
			break
		}
	case *scanArm:
		r.must("decide the setup's sources", r.settleAll(1))
		at = a.clocks[1].Now().Truncate(time.Minute).Add(time.Minute)
	}
	checkpoint, revision := r.w.checkpoint()
	source, mailboxes := r.identity(), r.w.identity(native.MailboxStream)
	if registration == 0 || checkpoint.SourceStreamID != source || checkpoint.SourceSeq < registration ||
		checkpoint.MailboxStreamID != mailboxes || checkpoint.OpenRebuild != nil || checkpoint.OpenCopyFloorSeq != nil ||
		checkpoint.CoveredCopySeq == nil || *checkpoint.CoveredCopySeq > r.w.streamLast(native.MailboxStream) {
		r.t.Fatalf("B does not honestly cover the committed setup registration at %d: %+v", registration, checkpoint)
	}
	for _, c := range modelContexts {
		for _, message := range r.w.mailbox(c) {
			if message.seq > *checkpoint.CoveredCopySeq {
				r.t.Fatalf("B covers %d but setup mailbox %s holds a write at %d", *checkpoint.CoveredCopySeq, c, message.seq)
			}
		}
	}
	point := &initializationPoint{
		key:       store.PointKey(0, mailboxes, source, *checkpoint.CoveredCopySeq, at.Unix()/60),
		mailboxes: mailboxes, source: position{source, checkpoint.SourceSeq},
		covered: *checkpoint.CoveredCopySeq, minute: at.Unix() / 60,
	}
	if a, ok := r.arm.(*scanArm); ok {
		clk := a.clocks[1]
		clk.Advance(at.Sub(clk.Now()))
		armed := clk.AwaitArmedWhere(r.t, "the storage owner's checkpoint timer after the minute boundary", func(armed []time.Time) bool {
			now := clk.Now()
			return slices.ContainsFunc(armed, func(due time.Time) bool {
				return due.After(now) && !due.After(now.Add(receiveWait))
			})
		})
		due := armed[0]
		if due.Unix()/60 != point.minute {
			r.t.Fatalf("B's storage timer is due at %s, outside witness minute %d", due, point.minute)
		}
		clk.Advance(due.Sub(clk.Now()))
		testwait.Until(r.t, "the storage owner's existing checkpoint timer to store B's point", func() (uint64, bool) {
			_, seq, found := r.w.stateKey(point.key)
			return seq, found
		})
		r.w.clockFloor = clk.Now()
		_, after := r.w.checkpoint()
		if after != revision {
			r.t.Fatalf("the storage timer rewrote B's checkpoint from revision %d to %d", revision, after)
		}
	}
	data, pointRevision, found := r.w.stateKey(point.key)
	if want := fmt.Sprintf(`{"source_start":%d}`, point.source.seq); !found || string(data) != want {
		r.t.Fatalf("B's owner-written point %s is %q (present %t), want %s", point.key, data, found, want)
	}
	if r.kind == "router" && pointRevision+1 != revision || r.kind == "scan" && pointRevision <= revision {
		r.t.Fatalf("B's point/checkpoint revisions are %d/%d for the %s arm", pointRevision, revision, r.kind)
	}
	r.initialPoint, r.pointSeen = point, map[string]uint64{}
	r.auditPoints()
	r.t.Logf("B initialization witness: point=%s source=%s:%d mailboxes=%s covered=%d minute=%d",
		point.key, source, point.source.seq, mailboxes, point.covered, point.minute)
}

func (r *replay) auditPoints() bool {
	if r.initialPoint == nil {
		return false
	}
	points := r.w.points()
	witness, present := points[r.initialPoint.key]
	if !present || string(witness.Data) != fmt.Sprintf(`{"source_start":%d}`, r.initialPoint.source.seq) {
		r.t.Fatalf("B's recovery point %s is absent or changed", r.initialPoint.key)
	}
	later := false
	for _, key := range slices.Sorted(maps.Keys(points)) {
		message := points[key]
		parts := strings.Split(key, ".")
		if len(parts) != 6 {
			r.t.Fatalf("the recovery point key %s has %d parts, want six", key, len(parts))
		}
		minute, err := strconv.ParseInt(parts[5], 10, 64)
		r.must("decode a recovery point's minute", err)
		if message.Sequence > witness.Sequence {
			later = true
			if minute < r.initialPoint.minute {
				r.t.Fatalf("later recovery point %s at revision %d predates B's minute %d", key, message.Sequence, r.initialPoint.minute)
			}
		} else if key != r.initialPoint.key && minute >= r.initialPoint.minute {
			r.t.Fatalf("the earlier recovery point %s is not older than B's minute %d", key, r.initialPoint.minute)
		}
		if r.pointSeen[key] != message.Sequence {
			r.pointSeen[key] = message.Sequence
			r.t.Logf("observed recovery point: key=%s revision=%d value=%s after_B=%t", key, message.Sequence, message.Data, message.Sequence > witness.Sequence)
		}
	}
	return later
}

func (r *replay) assertInitializationRecovery(after modelState, logsFrom int, restoredThrough uint64, later, wantNoAdded bool) error {
	if r.initialPoint == nil || after.fanout.procs[after.fanout.ownerTerm].role == "stopped" {
		return nil
	}
	point := r.initialPoint
	var starts []slog.Record
	for _, record := range r.w.logs.Records()[logsFrom:] {
		if record.Message == "a recovery point decides the rebuild's start" {
			starts = append(starts, record)
		}
	}
	if len(starts) != 1 {
		return fmt.Errorf("the mailbox restore logged %d selected recovery points, want one", len(starts))
	}
	attrs := map[string]slog.Value{}
	starts[0].Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	for _, name := range []string{"partition", "source_start", "mailbox_floor", "restored_through"} {
		if attrs[name].Kind() != slog.KindUint64 {
			return fmt.Errorf("the recovery start lacks uint64 attribute %s: %v", name, attrs)
		}
	}
	if attrs["partition"].Uint64() != 0 || attrs["source_stream_id"].String() != r.identity() ||
		attrs["restored_through"].Uint64() != restoredThrough {
		return fmt.Errorf("the selected recovery names a different partition or restored stream: %v", attrs)
	}
	if wantNoAdded && later {
		return fmt.Errorf("the selected k=1 recovery has points after B, so B's exact selection is not established")
	}
	if later {
		key := strings.TrimPrefix(attrs["point"].String(), "$KV."+topology.FanoutStateBucket+".")
		if _, observed := r.pointSeen[key]; !observed {
			return fmt.Errorf("the recovery selected unobserved point %s after B", attrs["point"].String())
		}
		r.t.Logf("a later owner-written point decides recovery: attributes=%v", attrs)
		return nil
	}
	added, ok := attrs["added_contexts"].Any().([]store.ContextReplay)
	if attrs["point"].String() != "$KV."+topology.FanoutStateBucket+"."+point.key ||
		attrs["source_stream_id"].String() != r.identity() || attrs["source_start"].Uint64() != point.source.seq ||
		attrs["mailbox_floor"].Uint64() != point.covered || attrs["restored_through"].Uint64() != restoredThrough ||
		!ok || added == nil || wantNoAdded && len(added) != 0 {
		return fmt.Errorf("the selected recovery does not name B: attributes=%v witness=%+v restored_through=%d", attrs, point, restoredThrough)
	}
	chain, err := listenerwire.NewRecoveryChain(bus.Stream, r.identity(), r.links...)
	if err != nil {
		return err
	}
	mapped, connected := chain.Map(point.source.identity, point.source.seq)
	if !connected || mapped != attrs["source_start"].Uint64() || r.modelAt(r.identity(), mapped) != 0 {
		return fmt.Errorf("B's source %s:%d maps to %d (connected %t), not the model's omitted prefix", point.source.identity, point.source.seq, mapped, connected)
	}
	if wantNoAdded && after.fanout.rebuildAt != 1 {
		return fmt.Errorf("B maps to the prefix before D1, but the selected k=1 model rebuild starts at %d", after.fanout.rebuildAt)
	}
	r.t.Logf("selected B recovery: native_start_after=%d model_start_at=%d mailbox_floor=%d restored_through=%d",
		mapped, after.fanout.rebuildAt, point.covered, restoredThrough)
	return nil
}

// ownerRevision is the owner key's revision now.
func (r *replay) ownerRevision() uint64 {
	_, rev, _ := r.w.stateKey("owner.0")
	return rev
}

// mailboxSnap is a snapshot of ENVOY_MAILBOXES, the arm's mailbox messages that stood for the
// model's mailbox messages when it was taken, in stream order, and those of them expire had
// deleted then.
type mailboxSnap struct {
	snap    testnats.StreamSnapshot
	seqs    []uint64
	expired map[uint64]bool
}

// takeMailboxSnap takes a mailboxSnap now.
func (r *replay) takeMailboxSnap() mailboxSnap {
	return mailboxSnap{snap: r.w.snapshot(native.MailboxStream), seqs: r.armItems(), expired: maps.Clone(r.expired)}
}

// snapshotAt takes, in a profile that takes a restore, the snapshots a restore of the model's
// counts items, records and checkpoint takes.
func (r *replay) snapshotAt(items, records, checkpoint int) {
	if _, ok := r.mailboxSnaps[items]; !ok {
		r.mailboxSnaps[items] = r.takeMailboxSnap()
	}
	if _, ok := r.notificationSnaps[records]; !ok {
		r.notificationSnaps[records] = r.w.snapshot(bus.Stream)
	}
	if _, ok := r.stateSnaps[checkpoint]; !ok {
		r.stateSnaps[checkpoint] = r.w.snapshot(stateStream)
	}
}

// snapshotAfter takes the snapshots of a profile that takes a restore after a step, until its
// restore.
func (r *replay) snapshotAfter(after modelState) {
	if !takesRestore(r.profile) || len(r.links) > 0 || after.sid > 1 || after.fanout.rebuildTo > 0 {
		return
	}
	r.snapshotAt(len(after.items), len(after.stream), after.fanout.cpSeq)
	if after.action == "restartOwner" {
		r.restartedMailboxSnaps[len(after.items)] = r.takeMailboxSnap()
		r.restartedNotificationSnaps[len(after.stream)] = r.w.snapshot(bus.Stream)
	}
}

// armItems are the arm's mailbox messages that stand for model mailbox messages, in stream order:
// every message of a model context's mailbox but the setup's baseline and the term markers, which
// the model leaves out.
func (r *replay) armItems() []uint64 {
	var seqs []uint64
	for _, c := range modelContexts {
		for _, m := range r.w.mailbox(c) {
			if !r.baseline[m.seq] && m.kind != native.MarkerTerm {
				seqs = append(seqs, m.seq)
			}
		}
	}
	for seq := range r.expired {
		seqs = append(seqs, seq)
	}
	sortUnique(&seqs)
	return seqs
}

// identity is ENVOY_NOTIFICATIONS' identity now.
func (r *replay) identity() string { return r.w.identity(bus.Stream) }

// addRecord records seq, of ENVOY_NOTIFICATIONS now, as the arm's record of the model's next
// record, and in an authority profile holds the record within its epoch's freshness window.
func (r *replay) addRecord(seq uint64) {
	r.records = append(r.records, position{r.identity(), seq})
	if !authorityProfile(r.profile) {
		return
	}
	at := r.w.storedAt(seq)
	if r.epoch.IsZero() {
		r.epoch = at
	}
	if at.Sub(r.epoch) > freshnessWindow-time.Second {
		r.t.Fatalf("model replay unavailable: the authority profile's epoch ran %s on the wall clock, past the %s freshness window that stands for it", at.Sub(r.epoch), freshnessWindow)
	}
}

// seqIn is model position p's record as a sequence of ENVOY_NOTIFICATIONS under identity: its own
// where it was stored under identity, or under an identity a chain of the replay's restores leads
// from to identity, each of which kept it; false where no restore kept it there.
func (r *replay) seqIn(p int, identity string) (uint64, bool) {
	if p < 1 || p > len(r.records) {
		return 0, false
	}
	rec := r.records[p-1]
	for id, steps := rec.identity, 0; steps <= len(r.links); steps++ {
		if id == identity {
			return rec.seq, true
		}
		next := ""
		for _, link := range r.links {
			if link.From == id && rec.seq <= link.RestoredThrough {
				next = link.To
			}
		}
		if next == "" {
			return 0, false
		}
		id = next
	}
	return 0, false
}

// modelAt is the newest model position whose record lies at or below seq of ENVOY_NOTIFICATIONS
// under identity, 0 for none.
func (r *replay) modelAt(identity string, seq uint64) int {
	at := 0
	for p := 1; p <= len(r.records); p++ {
		if s, ok := r.seqIn(p, identity); ok && s <= seq {
			at = p
		}
	}
	return at
}

// modelOf is the model position whose record is seq of ENVOY_NOTIFICATIONS under identity, 0 for
// none.
func (r *replay) modelOf(identity string, seq uint64) int {
	for p := 1; p <= len(r.records); p++ {
		if s, ok := r.seqIn(p, identity); ok && s == seq {
			return p
		}
	}
	return 0
}

// awaitAck is the arm's durable's acknowledgement floor after a commit step, once the server has
// taken each acknowledgement of the durable the arm sent: an acknowledgement is a publish the
// server takes after the step that sent it returned, and once a connection's flush is answered its
// proxy holds the subject of every publish it sent before. With none sent the floor is read at
// once; one the server does not apply, as a hand-back of a delivery its subject cannot tell from an
// acknowledgement, is waited for briefly.
func (r *replay) awaitAck() uint64 {
	r.t.Helper()
	sent := uint64(0)
	for _, c := range r.arm.connections() {
		ctx, cancel := stepContext(r.t)
		err := c.conn.FlushWithContext(ctx)
		cancel()
		if err != nil {
			r.t.Fatalf("flush a storage connection of the arm: %v", err)
		}
		for _, subject := range c.proxy.TakeSubjects(r.t) {
			if seq, ok := acknowledgedSource(subject, r.w.durable.Durable); ok {
				sent = max(sent, seq)
				if r.w.retained != nil {
					r.w.retained.write("await_ack_subject", map[string]any{
						"connection": r.w.retained.connectionID(c.conn), "subject": subject, "source_seq": seq,
						"payload_classification": "unobservable",
					})
				}
			}
		}
	}
	floor := r.w.ackFloor()
	deadline := time.Now().Add(2 * time.Second)
	for floor < sent && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		floor = r.w.ackFloor()
	}
	if r.w.retained != nil {
		r.w.retained.write("await_ack_result", map[string]any{"highest_subject_source": sent, "ack_floor": floor})
	}
	return floor
}

// acknowledgedSource is the stream sequence an acknowledgement subject of consumer names, and
// whether subject is one: nats-server's $JS.ACK.<stream>.<consumer>.<delivered>.<stream seq>.…, or
// the form with the domain and the account's hash before the stream.
func acknowledgedSource(subject, consumer string) (uint64, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 2 || tokens[0] != "$JS" || tokens[1] != "ACK" {
		return 0, false
	}
	i := slices.Index(tokens, consumer)
	if i < 0 || i+2 >= len(tokens) {
		return 0, false
	}
	seq, err := strconv.ParseUint(tokens[i+2], 10, 64)
	return seq, err == nil
}
