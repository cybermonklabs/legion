package envoyload

// census_cases.go drives H10B's census reader cases (COUNTERS.md, "The reader cases"): C0, the
// stable profile; C1, the stored-row eligibility; C3, the record-only loss; C4, the full erasure;
// and C5, the same sequence at a new time. C2's awaited evidence is the contract capture's
// (capture-contract.yaml): its census start and count barriers run there, not here.
//
// Each case runs isolated, in a Job and stream state of its own, and makes the changes its row
// names and no other: a change outside the case's scope, or any change before the profile's
// producers stop, is refused before it is made. Every step keeps the harness's host clock before
// and after it. The cases keep their evidence explicit: every committed record the harness read,
// each listener's observations, the census durable's floor and pin, every stream read that proves
// a removal, each process generation's reset counter, each scripted identity by name, and the
// holds, which end within the census durable's pin TTL. At a case's final observation every
// listener holds before its next fetch, after all counted work is committed, and then stops
// cleanly. The stream's first sequence is read before and after each deliberate restart, and a
// change the case did not make fails its row.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/store"
)

// The census reader cases, by the start each names in comparison-v1's census.segments[].start.
const (
	CensusCaseStableProfile        = "stable_profile"
	CensusCaseStoredRowEligibility = "stored_row_eligibility"
	CensusCaseRecordOnlyLoss       = "record_only_loss"
	CensusCaseFullErasure          = "full_erasure"
	CensusCaseSameSequenceNewTime  = "same_sequence_new_time"
)

// The changes a reader case can make, each a step of its record.
const (
	MutationRegister       = "register"
	MutationPutInterestRow = "put_interest_row"
	MutationAddSubject     = "add_private_subject"
	MutationPublish        = "publish"
	MutationDeleteMessage  = "delete_message"
	MutationPurgePrefix    = "purge_prefix"
	MutationDeleteBucket   = "delete_census_bucket"
	MutationDeleteConsumer = "delete_census_consumer"
	MutationStop           = "sigterm"
	MutationStart          = "start"
	MutationHold           = "hold"
	MutationRelease        = "release"
)

// censusCaseScopes is each case's scope: the changes its row names. C0 makes none.
var censusCaseScopes = map[string][]string{
	CensusCaseStableProfile:        {},
	CensusCaseStoredRowEligibility: {MutationRegister, MutationPutInterestRow, MutationAddSubject, MutationPublish},
	CensusCaseRecordOnlyLoss:       {MutationHold, MutationRelease, MutationPublish, MutationDeleteMessage, MutationStop, MutationDeleteBucket, MutationStart},
	CensusCaseFullErasure:          {MutationPublish, MutationStop, MutationDeleteBucket, MutationDeleteConsumer, MutationPurgePrefix, MutationDeleteMessage, MutationStart, MutationHold},
	CensusCaseSameSequenceNewTime:  {MutationStop, MutationDeleteBucket, MutationDeleteConsumer, MutationStart, MutationHold},
}

// The scripted counts of the cases' rows.
const (
	// censusCaseBatch is the messages each hold of C3 publishes, the middle one removed.
	censusCaseBatch = 3
	// fullErasureFixtures and fullErasureRetained are C4's fixtures and how many of them its
	// prefix removal leaves: more than censusstate.MaxAwaited, so the recount is an exact
	// identity property, never an allowance.
	fullErasureFixtures = 300
	fullErasureRetained = 258
	// fullErasureFresh is C4's fresh messages, the fourth of them removed unread.
	fullErasureFresh = 7
)

// CensusCaseControl is the tagged observation control of a case's listeners, by instance id
// (listener_control.go is its client of the control routes). A hold of every listener awaits
// each listener's report at once, so Await is called from several goroutines.
type CensusCaseControl interface {
	Arm(ctx context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error)
	Release(ctx context.Context, instance, holdID string) error
	Seq(ctx context.Context, instance string) (uint64, error)
	Await(ctx context.Context, instance string, after uint64, match func(listenertest.Event) bool) (listenertest.Event, error)
	CensusRecord(ctx context.Context, instance string) (listenertest.CensusRecord, error)
	RecipientRowObserved(ctx context.Context, instance, sessionID, subject string) (listenertest.RecipientRow, error)
}

// PrivateStreamConfig is the part of the case's private test stream C1 reads: its subjects, its
// retention and its storage.
type PrivateStreamConfig struct {
	Name      string   `json:"name"`
	Subjects  []string `json:"subjects"`
	Retention string   `json:"retention"`
	Storage   string   `json:"storage"`
}

// CensusCaseStream is the harness's own reads and changes of the stream, the census bucket and
// durable, the interest bucket and the private test stream, as harness-admin and harness.
type CensusCaseStream interface {
	Publish(ctx context.Context, subject string, payload []byte) (uint64, error)
	DeleteMessage(ctx context.Context, seq uint64) error
	// PurgeBelow removes every message below seq.
	PurgeBelow(ctx context.Context, seq uint64) error
	Bounds(ctx context.Context) (StreamBounds, error)
	// HasMessage is the stream's STREAM.MSG.GET of seq and its raw answer: false for the answer
	// that holds no message, an error for any other failure, which proves nothing.
	HasMessage(ctx context.Context, seq uint64) (bool, []byte, error)
	CensusConsumer(ctx context.Context) (CensusPin, error)
	DeleteCensusBucket(ctx context.Context) error
	DeleteCensusConsumer(ctx context.Context) error
	// ReadCommitted is the harness's read of census/frontier: ErrNoCensusRecord where none is.
	ReadCommitted(ctx context.Context) (CensusCommitted, error)
	InterestRow(ctx context.Context, sessionID string) (store.Interest, bool, error)
	// PutInterestRow stores row in the interest bucket through the harness's own user and
	// answers the bytes it stored.
	PutInterestRow(ctx context.Context, row store.Interest) ([]byte, error)
	PrivateStream(ctx context.Context) (PrivateStreamConfig, error)
	AddPrivateSubject(ctx context.Context, subject string) error
}

// CaseRegistration is a normal registration a case sends through a listener's /v1: the session,
// its own agent subject, and its topics.
type CaseRegistration struct {
	SessionID      string   `json:"session_id"`
	SelfSubscribed bool     `json:"self_subscribed"`
	Topics         []string `json:"topics"`
}

// EligibilityFixture is one of C1's sessions: it registers normally with its own inbox and
// RegisterTopic alone; an excluded fixture then has the older row topics RowTopics added to its
// stored row; Subject is the subject published, and Expected the recipients it is declared to
// count for that subject: 0 for an excluded fixture, 1 for a positive control.
type EligibilityFixture struct {
	SessionID     string   `json:"session_id"`
	RegisterTopic string   `json:"register_topic"`
	RowTopics     []string `json:"row_topics"`
	Subject       string   `json:"subject"`
	Expected      int      `json:"expected"`
}

// The subjects of C1's fixtures.
const (
	eligibilityTeamSubject      = "notifications.team.judged-squad"
	eligibilityExceptionSubject = "notifications.envoy.exceptions.foo.bar"
)

// C1Fixtures is C1's fixture set: notifications.team.judged-squad excluded for an older row of
// notifications.> and one of *.team.>, the controller lane excluded for a row of the lane itself
// without its role, notifications.envoy.exceptions.foo.bar excluded for the pair
// notifications.envoy.exceptions.foo.* and notifications.envoy.exceptions.*.bar, and a literal
// positive control of each of the two subjects.
func C1Fixtures(controllerLane string) []EligibilityFixture {
	return []EligibilityFixture{
		{SessionID: "ses_c1_all_notifications", RegisterTopic: "notifications.c1.unmatched.all", RowTopics: []string{"notifications.>"}, Subject: eligibilityTeamSubject},
		{SessionID: "ses_c1_any_team", RegisterTopic: "notifications.c1.unmatched.team", RowTopics: []string{"*.team.>"}, Subject: eligibilityTeamSubject},
		{SessionID: "ses_c1_controller_lane", RegisterTopic: "notifications.c1.unmatched.lane", RowTopics: []string{controllerLane}, Subject: controllerLane},
		{SessionID: "ses_c1_exception_pair", RegisterTopic: "notifications.c1.unmatched.pair", RowTopics: []string{"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar"}, Subject: eligibilityExceptionSubject},
		{SessionID: "ses_c1_team_literal", RegisterTopic: eligibilityTeamSubject, Subject: eligibilityTeamSubject, Expected: 1},
		{SessionID: "ses_c1_exception_literal", RegisterTopic: eligibilityExceptionSubject, Subject: eligibilityExceptionSubject, Expected: 1},
	}
}

const (
	// censusCaseSubject is the stream subject of the census cases' own messages: a team topic,
	// which the stream captures and no session follows, as the makers' subjects are
	// (events_counters.go, plantGapSubject).
	censusCaseSubject = "notifications.team.envoyload-census-case"
	// censusCaseLaneProject is the project of the controller lane C1 excludes: a project of the
	// case's own, whose controller role no session of the run holds or claims, so the lane's one
	// message reaches no session the case did not declare.
	censusCaseLaneProject = "envoyload-c1"
)

// C1ControllerLane is the controller notice lane C1 excludes for a session without its role: the
// lane of the case's own project, as bus.ControllerNoticeLane builds it from that project's
// controller role (contracts.ControllerRoleToken), the one pair of names the listener reads.
func C1ControllerLane() string {
	lane, _ := bus.ControllerNoticeLane(contracts.ControllerRoleToken(censusCaseLaneProject))
	return lane
}

// ReadCensusPinnedTTL reads the census durable's pin TTL (bus.CensusDurable's PinnedTTL), within
// which a case's census-before-fetch holds must end, with one consumer-info read through conn, a
// connection whose user may read a consumer's info. A durable that does not read, or that has no
// pin, is an error naming the durable.
func ReadCensusPinnedTTL(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return 0, err
	}
	consumer, err := js.Consumer(ctx, bus.Stream, bus.CensusDurable)
	if err != nil {
		return 0, fmt.Errorf("the census durable %s: %w", bus.CensusDurable, err)
	}
	pin := consumer.CachedInfo().Config.PinnedTTL
	if pin <= 0 {
		return 0, fmt.Errorf("the census durable %s has no pin", bus.CensusDurable)
	}
	return pin, nil
}

// ObserverCensusStream is a census case's stream on the run's observer connection, Conn, whose user
// reads the JetStream API and changes nothing (NewObserverUser): the committed record
// (NATSCensusCommitted), the stream's bounds and the census durable, each timed on Now. It is the
// whole stream of C0, the stable profile, whose scope makes no change and which reads nothing else;
// every change, and every read only another case makes, is refused, naming it.
type ObserverCensusStream struct {
	Conn *nats.Conn
	Now  func() time.Time
}

var _ CensusCaseStream = ObserverCensusStream{}

// refused is the error of a call the observer's census stream does not make.
func (s ObserverCensusStream) refused(call string) error {
	return fmt.Errorf("the observer connection's census stream makes no %s: it reads only what %s reads", call, CensusCaseStableProfile)
}

func (s ObserverCensusStream) Publish(context.Context, string, []byte) (uint64, error) {
	return 0, s.refused("publish")
}

func (s ObserverCensusStream) DeleteMessage(context.Context, uint64) error {
	return s.refused("delete of a message")
}

func (s ObserverCensusStream) PurgeBelow(context.Context, uint64) error {
	return s.refused("purge")
}

func (s ObserverCensusStream) HasMessage(context.Context, uint64) (bool, []byte, error) {
	return false, nil, s.refused("read of a removed message")
}

func (s ObserverCensusStream) DeleteCensusBucket(context.Context) error {
	return s.refused("delete of the census bucket")
}

func (s ObserverCensusStream) DeleteCensusConsumer(context.Context) error {
	return s.refused("delete of the census durable")
}

func (s ObserverCensusStream) InterestRow(context.Context, string) (store.Interest, bool, error) {
	return store.Interest{}, false, s.refused("read of an interest row")
}

func (s ObserverCensusStream) PutInterestRow(context.Context, store.Interest) ([]byte, error) {
	return nil, s.refused("put of an interest row")
}

func (s ObserverCensusStream) PrivateStream(context.Context) (PrivateStreamConfig, error) {
	return PrivateStreamConfig{}, s.refused("read of the private test stream")
}

func (s ObserverCensusStream) AddPrivateSubject(context.Context, string) error {
	return s.refused("change of the private test stream")
}

// ReadCommitted is the observer's read of census/frontier (NATSCensusCommitted).
func (s ObserverCensusStream) ReadCommitted(ctx context.Context) (CensusCommitted, error) {
	js, err := s.Conn.JetStream()
	if err != nil {
		return CensusCommitted{}, err
	}
	return NATSCensusCommitted(js, s.Now)(ctx)
}

// Bounds is the notification stream's first and last sequence and its creation time, from one
// stream info request, whose answer it keeps as the server sent it.
func (s ObserverCensusStream) Bounds(ctx context.Context) (StreamBounds, error) {
	msg, err := s.Conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	if err != nil {
		return StreamBounds{}, fmt.Errorf("the stream %s's info: %w", bus.Stream, err)
	}
	var answer struct {
		Created time.Time `json:"created"`
		State   struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
		} `json:"state"`
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	switch err := json.Unmarshal(msg.Data, &answer); {
	case err != nil:
		return StreamBounds{}, fmt.Errorf("the stream %s's info answered %q: %w", bus.Stream, msg.Data, err)
	case answer.Error != nil:
		return StreamBounds{}, fmt.Errorf("the stream %s's info: %s", bus.Stream, answer.Error.Description)
	}
	return StreamBounds{ReadAt: s.Now(), FirstSeq: answer.State.FirstSeq, LastSeq: answer.State.LastSeq, Created: answer.Created, Raw: msg.Data}, nil
}

// CensusConsumer is the census durable as its consumer info reads it: when it was made, its
// acknowledgement floor and the client its priority group pins; a durable the stream does not hold
// is one not found.
func (s ObserverCensusStream) CensusConsumer(ctx context.Context) (CensusPin, error) {
	js, err := jetstream.New(s.Conn)
	if err != nil {
		return CensusPin{}, err
	}
	consumer, err := js.Consumer(ctx, bus.Stream, bus.CensusDurable)
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return CensusPin{ReadAt: s.Now()}, nil
	case err != nil:
		return CensusPin{}, fmt.Errorf("the census durable %s: %w", bus.CensusDurable, err)
	}
	info := consumer.CachedInfo()
	pin := CensusPin{ReadAt: s.Now(), Found: true, Created: info.Created, AckFloorStream: info.AckFloor.Stream}
	for _, g := range info.PriorityGroups {
		if g.Group == bus.CensusPriorityGroup {
			pin.PinnedClient = g.PinnedClientID
		}
	}
	return pin, nil
}

// CensusCaseRun is one run of a reader case: its listeners, their control, processes, scrapes and
// registrations, the stream, the scripted inputs, the census durable's pin TTL and the bound of
// each wait, when the profile's producers stopped, and the host clock.
type CensusCaseRun struct {
	Case      string
	Listeners []ReplicaProcess
	// NextInstance names the generation that replaces a stopped one.
	NextInstance func(ReplicaProcess) string
	Control      CensusCaseControl
	Stream       CensusCaseStream
	Processes    ReplicaController
	Scrape       func(ctx context.Context, instance string) (CensusScrape, error)
	Register     func(ctx context.Context, instance string, r CaseRegistration) error
	// Profile is C0's scripted set and its unchanged provisional profile.
	Profile func(ctx context.Context) error
	// Build is the listeners' kind: tagged for C1, C3, C4 and C5.
	Build CensusBuildKind
	// Subject is the stream subject of the case's own messages.
	Subject string
	// ControllerLane is the controller lane C1 excludes for a session without its role.
	ControllerLane   string
	PinnedTTL        time.Duration
	Bound            time.Duration
	ProducersStopped time.Time
	// StoreObject stores the raw answer of a stream read that proves a removal as an object of the
	// attempt and answers its reference, which the record names.
	StoreObject func(ctx context.Context, name string, data []byte) (ObjectRef, error)
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

// CaseStep is one step of a case: what it did and to which listener, whether it changed
// anything, its host-clock bracket, and its error.
type CaseStep struct {
	Op        string    `json:"op"`
	Mutation  bool      `json:"mutation"`
	Instance  string    `json:"instance,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Error     *string   `json:"error"`
}

// CensusCaseHold is one hold of every listener at census-before-fetch: each listener's hold id,
// when the first was armed, when the holder reported reaching it, which listener that was, and
// when the hold ended.
type CensusCaseHold struct {
	IDs       map[string]string `json:"ids"`
	ArmedAt   time.Time         `json:"armed_at"`
	ReachedAt time.Time         `json:"reached_at"`
	Holder    string            `json:"holder"`
	EndedAt   time.Time         `json:"ended_at"`
}

// HostBracket is C5's host times: T1 just before the restart and T2 just after both listeners'
// current baseline observations.
type HostBracket struct {
	T1 time.Time `json:"t1"`
	T2 time.Time `json:"t2"`
}

// EligibilityReadiness is one listener's recipient-row-observed report of one fixture, read once
// the fixture's premises held there.
type EligibilityReadiness struct {
	Instance string                    `json:"instance"`
	At       time.Time                 `json:"at"`
	Report   listenertest.RecipientRow `json:"report"`
}

// EligibilityPublish is one of C1's publishes.
type EligibilityPublish struct {
	Subject   string    `json:"subject"`
	StreamSeq uint64    `json:"stream_seq"`
	At        time.Time `json:"at"`
}

// EligibilityEvidence is C1's evidence: the fixtures, the hash of each seeded row, the private
// stream before and after its subject was added, each readiness report, the declared counts and
// when they were declared, the publishes, when the case first read a metric, after the
// declaration, and each published message's session recipients as the census observed them.
type EligibilityEvidence struct {
	Fixtures          []EligibilityFixture   `json:"fixtures"`
	SeededSHA256      map[string]string      `json:"seeded_sha256"`
	PrivateBefore     PrivateStreamConfig    `json:"private_before"`
	PrivateAfter      PrivateStreamConfig    `json:"private_after"`
	Readiness         []EligibilityReadiness `json:"readiness"`
	Declared          []EligibilityFixture   `json:"declared"`
	DeclaredAt        time.Time              `json:"declared_at"`
	Published         []EligibilityPublish   `json:"published"`
	FirstMetricReadAt *time.Time             `json:"first_metric_read_at"`
	Messages          []EligibilityMessage   `json:"messages"`
}

// CensusRemovalReadFailure is a stream read of a sequence the case removed that proved nothing:
// its answer (timeout, denied or error), when it was read and its error.
type CensusRemovalReadFailure struct {
	Seq    uint64    `json:"stream_seq"`
	Answer string    `json:"answer"`
	ReadAt time.Time `json:"read_at"`
	Error  string    `json:"error"`
}

// CensusResetStart is where the case starts following one process generation's census reset
// counter: read at the case's start for a generation already running, and 0 for a generation the
// case started (Started), whose new process's counter starts at 0.
type CensusResetStart struct {
	InstanceID string       `json:"instance_id"`
	At         time.Time    `json:"at"`
	Value      MetricSample `json:"value"`
	Started    bool         `json:"started"`
}

// CensusStoredRead is one listener's envoy_stream_messages_stored_total by family at a scrape of
// C0's window: at its start, just after the case read the committed record whose frontier the
// window starts from (Frontier), and at its end, after the final observation.
type CensusStoredRead struct {
	InstanceID string             `json:"instance_id"`
	At         time.Time          `json:"at"`
	Frontier   uint64             `json:"frontier"`
	Stored     map[string]float64 `json:"stored"`
}

// CensusCaseRestart is the evidence of the restart that opens a case's new segment, read with
// every listener down, just before the start: the stream's first sequence, and the acknowledgement
// floor the census durable saved where it survived, none where the case deleted it.
type CensusCaseRestart struct {
	FirstSeq   uint64    `json:"first_seq"`
	SavedFloor *uint64   `json:"saved_floor"`
	StartedAt  time.Time `json:"started_at"`
}

// CensusCaseRecord is a case's record: with the listeners' build, each read the case made and the
// stream's bounds at its fence, the evidence CensusComparisonOf builds the census comparison from.
type CensusCaseRecord struct {
	Case         string                     `json:"case"`
	Build        CensusBuildKind            `json:"build"`
	Steps        []CaseStep                 `json:"steps"`
	Committed    []CensusCommitted          `json:"committed"`
	Observations []CensusObservation        `json:"observations"`
	Pins         []CensusPin                `json:"pins"`
	Bounds       []StreamBounds             `json:"bounds"`
	Fence        *StreamBounds              `json:"fence"`
	Removals     []CensusRemoval            `json:"removals"`
	Resets       []CensusResetRead          `json:"resets"`
	ResetStarts  []CensusResetStart         `json:"reset_starts"`
	FailedReads  []CensusRemovalReadFailure `json:"failed_reads"`
	StoredReads  []CensusStoredRead         `json:"stored_reads"`
	Identities   map[string][]uint64        `json:"identities"`
	Holds        []CensusCaseHold           `json:"holds"`
	Restart      *CensusCaseRestart         `json:"restart,omitempty"`
	HostBracket  *HostBracket               `json:"host_bracket,omitempty"`
	Eligibility  *EligibilityEvidence       `json:"eligibility,omitempty"`
	Verdict      string                     `json:"verdict"`
	Problems     []string                   `json:"problems"`
}

// censusCase is a run in progress and its record.
type censusCase struct {
	*CensusCaseRun
	rec CensusCaseRecord
}

func newCensusCase(r *CensusCaseRun) *censusCase {
	return &censusCase{CensusCaseRun: r, rec: CensusCaseRecord{Case: r.Case, Build: r.Build, Steps: []CaseStep{}, Committed: []CensusCommitted{},
		Observations: []CensusObservation{}, Pins: []CensusPin{}, Bounds: []StreamBounds{}, Removals: []CensusRemoval{},
		Resets: []CensusResetRead{}, ResetStarts: []CensusResetStart{}, FailedReads: []CensusRemovalReadFailure{}, StoredReads: []CensusStoredRead{},
		Identities: map[string][]uint64{}, Holds: []CensusCaseHold{}, Problems: []string{}}}
}

// Run runs the case and answers its record: pass, or fail with its problems; C0's unexplained
// change of the census is incomplete, never an allowance. A case that changes anything starts only
// once the profile's producers have stopped, on listeners built with envoy_observation_test, whose
// control holds and reports what the case reads.
func (r *CensusCaseRun) Run(ctx context.Context) CensusCaseRecord {
	c := newCensusCase(r)
	var err error
	switch {
	case r.StoreObject == nil:
		err = errors.New("the case has no store for the raw reads that prove its removals")
	case len(censusCaseScopes[r.Case]) > 0 && (r.ProducersStopped.IsZero() || r.ProducersStopped.After(r.Now())):
		err = fmt.Errorf("%s starts only after the profile's producers stopped", r.Case)
	case len(censusCaseScopes[r.Case]) > 0 && r.Build != CensusTagged:
		err = fmt.Errorf("%s needs listeners built with envoy_observation_test, and the run's are %s", r.Case, r.Build)
	case r.Case == CensusCaseStableProfile:
		err = c.stableProfile(ctx)
	case r.Case == CensusCaseStoredRowEligibility:
		err = c.storedRowEligibility(ctx)
	case r.Case == CensusCaseRecordOnlyLoss:
		err = c.recordOnlyLoss(ctx)
	case r.Case == CensusCaseFullErasure:
		err = c.fullErasure(ctx)
	case r.Case == CensusCaseSameSequenceNewTime:
		err = c.sameSequenceNewTime(ctx)
	default:
		err = fmt.Errorf("no census reader case %q", r.Case)
	}
	if err != nil {
		c.rec.Problems = append(c.rec.Problems, err.Error())
	}
	switch {
	case len(c.rec.Problems) == 0:
		c.rec.Verdict = VerdictPass
	case r.Case == CensusCaseStableProfile:
		c.rec.Verdict = VerdictIncomplete
	default:
		c.rec.Verdict = VerdictFail
	}
	return c.rec
}

func (c *censusCase) problem(format string, args ...any) {
	c.rec.Problems = append(c.rec.Problems, fmt.Sprintf(format, args...))
}

// step runs do as one step of the record.
func (c *censusCase) step(op, instance, detail string, mutation bool, do func() error) error {
	return runCaseStep(c.Now, &c.rec.Steps, op, instance, detail, mutation, do)
}

// runCaseStep runs do as one step appended to steps, timed on now, and answers its error named by
// the step.
func runCaseStep(now func() time.Time, steps *[]CaseStep, op, instance, detail string, mutation bool, do func() error) error {
	s := CaseStep{Op: op, Mutation: mutation, Instance: instance, Detail: detail, StartedAt: now()}
	err := do()
	s.EndedAt = now()
	if err != nil {
		s.Error = new(err.Error())
	}
	*steps = append(*steps, s)
	if err != nil {
		return fmt.Errorf("%s %s %s: %w", op, instance, detail, err)
	}
	return nil
}

// mutate makes the change kind as a step, once the case's scope holds it and the profile's
// producers have stopped; it refuses any other before do runs.
func (c *censusCase) mutate(kind, instance, detail string, do func() error) error {
	switch {
	case !slices.Contains(censusCaseScopes[c.Case], kind):
		return fmt.Errorf("%s makes no %s: it is outside the case's row", c.Case, kind)
	case c.ProducersStopped.IsZero() || c.ProducersStopped.After(c.Now()):
		return fmt.Errorf("%s: a %s before the profile's producers stopped is refused", c.Case, kind)
	}
	return c.step(kind, instance, detail, true, do)
}

// until checks each second until check holds or the bound passes, and answers the last detail.
func (c *censusCase) until(ctx context.Context, what string, check func() (bool, string, error)) error {
	deadline := c.Now().Add(c.Bound)
	for {
		ok, detail, err := check()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if ok {
			return nil
		}
		if !c.Now().Before(deadline) {
			return fmt.Errorf("%s did not hold within %s: %s", what, c.Bound, detail)
		}
		if err := c.Sleep(ctx, min(time.Second, deadline.Sub(c.Now()))); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
}

// committed reads census/frontier and keeps it.
func (c *censusCase) committed(ctx context.Context) (CensusCommitted, error) {
	read, err := c.Stream.ReadCommitted(ctx)
	if err != nil {
		return read, err
	}
	return c.keepCommitted(ctx, read)
}

// keepCommitted stores r's raw value as an object of the attempt, names it as r's record and keeps
// r. A read with no raw value is no record the comparison can name, and fails the case.
func (c *censusCase) keepCommitted(ctx context.Context, r CensusCommitted) (CensusCommitted, error) {
	if len(r.Raw) == 0 {
		return r, fmt.Errorf("the read of census/frontier at revision %d kept no raw value", r.CommitRevision)
	}
	ref, err := c.StoreObject(ctx, fmt.Sprintf("census-cases/%s/committed-%d.json", c.Case, len(c.rec.Committed)), r.Raw)
	if err != nil {
		return r, fmt.Errorf("store the read of census/frontier at revision %d: %w", r.CommitRevision, err)
	}
	r.Record = &ref
	c.rec.Committed = append(c.rec.Committed, r)
	return r, nil
}

// committedUntil reads census/frontier until want holds of it.
func (c *censusCase) committedUntil(ctx context.Context, what string, want func(CensusCommitted) (bool, string)) (CensusCommitted, error) {
	var last CensusCommitted
	err := c.until(ctx, what, func() (bool, string, error) {
		read, err := c.Stream.ReadCommitted(ctx)
		if errors.Is(err, ErrNoCensusRecord) {
			return false, "the bucket holds no record", nil
		}
		if err != nil {
			return false, "", err
		}
		last = read
		ok, detail := want(read)
		return ok, detail, nil
	})
	if err != nil {
		return last, err
	}
	return c.keepCommitted(ctx, last)
}

// covering is a want of committedUntil: the record covers every seq.
func covering(seqs ...uint64) func(CensusCommitted) (bool, string) {
	return func(r CensusCommitted) (bool, string) {
		for _, s := range seqs {
			if !r.Covers(s) {
				return false, fmt.Sprintf("the record (baseline %d, frontier %d, awaited %v) does not cover %d", r.BaselineSequence, r.Frontier, r.Awaited, s)
			}
		}
		return true, ""
	}
}

// bounds reads the stream's bounds and its creation time, and keeps them; a read that names no
// creation time cannot tell a stream made anew from the stream the census counted, and fails.
func (c *censusCase) bounds(ctx context.Context) (StreamBounds, error) {
	b, err := c.Stream.Bounds(ctx)
	if err != nil {
		return b, err
	}
	c.rec.Bounds = append(c.rec.Bounds, b)
	if b.Created.IsZero() {
		return b, errors.New("the stream read names no creation time")
	}
	return b, nil
}

func (c *censusCase) pin(ctx context.Context) (CensusPin, error) {
	p, err := c.Stream.CensusConsumer(ctx)
	if err == nil {
		c.rec.Pins = append(c.rec.Pins, p)
	}
	return p, err
}

// publish publishes n messages of the case's subject and answers their sequences.
func (c *censusCase) publish(ctx context.Context, n int, what string) ([]uint64, error) {
	seqs := make([]uint64, 0, n)
	for i := range n {
		err := c.mutate(MutationPublish, "", fmt.Sprintf("%s %d", what, i+1), func() error {
			seq, err := c.Stream.Publish(ctx, c.Subject, fmt.Appendf(nil, "census case %s %s %d", c.Case, what, i+1))
			seqs = append(seqs, seq)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return seqs, nil
}

// remove deletes seq and proves the removal with the stream's read of it: a read that fails
// proves nothing, is kept with its answer and is read again until the bound, and a removal never
// proved fails the case.
func (c *censusCase) remove(ctx context.Context, seq uint64) error {
	if err := c.mutate(MutationDeleteMessage, "", fmt.Sprint(seq), func() error { return c.Stream.DeleteMessage(ctx, seq) }); err != nil {
		return err
	}
	var raw []byte
	if err := c.until(ctx, fmt.Sprintf("the stream read proving the removal of %d", seq), func() (bool, string, error) {
		present, answer, err := c.Stream.HasMessage(ctx, seq)
		switch {
		case err != nil:
			c.rec.FailedReads = append(c.rec.FailedReads, CensusRemovalReadFailure{Seq: seq, Answer: removalReadAnswer(err), ReadAt: c.Now(), Error: err.Error()})
			return false, fmt.Sprintf("the read failed, which proves nothing: %v", err), nil
		case present:
			return false, "the stream still holds it", nil
		}
		raw = answer
		return true, "", nil
	}); err != nil {
		return err
	}
	return c.proveRemovals(ctx, []uint64{seq}, RemovalNoMessage, RemovalAnswerNoMessage, raw)
}

// proveRemovals stores raw, the answer of the stream read that proves the removal of each of seqs,
// once, and keeps each removal with its kind, its answer and the stored object. A read with no raw
// answer proves nothing the comparison can name, and fails the case.
func (c *censusCase) proveRemovals(ctx context.Context, seqs []uint64, kind, answer string, raw []byte) error {
	if len(seqs) == 0 {
		return nil
	}
	first, last := seqs[0], seqs[len(seqs)-1]
	if len(raw) == 0 {
		return fmt.Errorf("the stream read proving the removal of %d to %d kept no raw answer", first, last)
	}
	ref, err := c.StoreObject(ctx, fmt.Sprintf("census-cases/%s/removal-%d-%d.json", c.Case, first, last), raw)
	if err != nil {
		return fmt.Errorf("store the read proving the removal of %d to %d: %w", first, last, err)
	}
	at := c.Now()
	for _, seq := range seqs {
		c.rec.Removals = append(c.rec.Removals, CensusRemoval{Seq: seq, Kind: kind, Answer: answer, Object: &ref, ProvedAt: at})
	}
	return nil
}

// removalReadAnswer is the answer of a stream read of a removed sequence that failed: a timeout,
// a denial, or any other error, none of which proves the removal.
func removalReadAnswer(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout):
		return RemovalAnswerTimeout
	case errors.Is(err, nats.ErrPermissionViolation) || strings.Contains(strings.ToLower(err.Error()), "permissions violation"):
		return RemovalAnswerDenied
	}
	return RemovalAnswerError
}

// holdAll holds every listener at census-before-fetch and waits for the holder's report that it
// waits there; every other listener's hold keeps it from taking the count.
func (c *censusCase) holdAll(ctx context.Context) (*CensusCaseHold, error) {
	hold := &CensusCaseHold{IDs: map[string]string{}}
	after := map[string]uint64{}
	ids := hold.IDs
	for _, l := range c.Listeners {
		seq, err := c.Control.Seq(ctx, l.InstanceID)
		if err != nil {
			return nil, fmt.Errorf("%s's control: %w", l.InstanceID, err)
		}
		after[l.InstanceID] = seq
		if hold.ArmedAt.IsZero() {
			hold.ArmedAt = c.Now()
		}
		if err := c.mutate(MutationHold, l.InstanceID, listenertest.BarrierCensusBeforeFetch, func() error {
			armed, err := c.Control.Arm(ctx, l.InstanceID, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
			ids[l.InstanceID] = armed.ID
			return err
		}); err != nil {
			return nil, err
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, c.Bound)
	defer cancel()
	type reach struct {
		instance string
		err      error
	}
	reached := make(chan reach, len(c.Listeners))
	var wg sync.WaitGroup
	for _, l := range c.Listeners {
		wg.Go(func() {
			_, err := c.Control.Await(waitCtx, l.InstanceID, after[l.InstanceID], func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Barrier == listenertest.BarrierCensusBeforeFetch && e.Hold == ids[l.InstanceID]
			})
			reached <- reach{l.InstanceID, err}
		})
	}
	var first reach
	for range c.Listeners {
		if r := <-reached; r.err == nil {
			first = r
			break
		}
	}
	cancel()
	wg.Wait()
	if first.instance == "" {
		return nil, fmt.Errorf("no listener reported waiting at %s within %s", listenertest.BarrierCensusBeforeFetch, c.Bound)
	}
	hold.ReachedAt, hold.Holder = c.Now(), first.instance
	c.rec.Holds = append(c.rec.Holds, *hold)
	return hold, nil
}

// endHold records the end of hold, which must come before the census durable's pin TTL passes.
func (c *censusCase) endHold(hold *CensusCaseHold) error {
	hold.EndedAt = c.Now()
	c.rec.Holds[len(c.rec.Holds)-1] = *hold
	if lasted := hold.EndedAt.Sub(hold.ArmedAt); lasted >= c.PinnedTTL {
		return fmt.Errorf("the hold at %s lasted %s, not shorter than the census durable's pin TTL %s", listenertest.BarrierCensusBeforeFetch, lasted, c.PinnedTTL)
	}
	return nil
}

// releaseAll releases hold on every listener.
func (c *censusCase) releaseAll(ctx context.Context, hold *CensusCaseHold) error {
	for _, l := range c.Listeners {
		if err := c.mutate(MutationRelease, l.InstanceID, listenertest.BarrierCensusBeforeFetch, func() error {
			return c.Control.Release(ctx, l.InstanceID, hold.IDs[l.InstanceID])
		}); err != nil {
			return err
		}
	}
	return c.endHold(hold)
}

// batch holds every listener, publishes three messages and removes the middle one, then releases
// the holds: the removal lands before any listener's next fetch.
func (c *censusCase) batch(ctx context.Context, name string) ([]uint64, error) {
	hold, err := c.holdAll(ctx)
	if err != nil {
		return nil, err
	}
	seqs, err := c.publish(ctx, censusCaseBatch, name)
	if err != nil {
		return nil, err
	}
	if err := c.remove(ctx, seqs[1]); err != nil {
		return nil, err
	}
	c.rec.Identities[name] = seqs
	c.rec.Identities[name+"_removed"] = []uint64{seqs[1]}
	return seqs, c.releaseAll(ctx, hold)
}

// observe takes each listener's observation of committed: its scrape, and on a tagged build its
// control's census read, each after the record's read; it answers the observations and why the
// first that does not match committed does not.
func (c *censusCase) observe(ctx context.Context, committed CensusCommitted) ([]CensusObservation, string, error) {
	observations := make([]CensusObservation, 0, len(c.Listeners))
	mismatch := ""
	for _, l := range c.Listeners {
		scrape, err := c.Scrape(ctx, l.InstanceID)
		if err != nil {
			return nil, "", fmt.Errorf("%s's scrape: %w", l.InstanceID, err)
		}
		o := scrape.Observation
		o.Kind = c.Build
		if c.Build == CensusTagged {
			record, err := c.Control.CensusRecord(ctx, l.InstanceID)
			if err != nil {
				return nil, "", fmt.Errorf("%s's control census read: %w", l.InstanceID, err)
			}
			o.Control = new(ControlReadOf(record, c.Now()))
		}
		matches, why := o.Judge(committed)
		o.MatchesSnapshot = new(matches)
		observations = append(observations, o)
		if !matches && mismatch == "" {
			mismatch = why
		}
	}
	return observations, mismatch, nil
}

// current waits until want accepts the committed record and every listener serves it, and keeps
// the record and the observations that matched it.
func (c *censusCase) current(ctx context.Context, what string, want func(CensusCommitted) (bool, string)) (CensusCommitted, error) {
	var committed CensusCommitted
	var observed []CensusObservation
	err := c.until(ctx, what, func() (bool, string, error) {
		read, err := c.Stream.ReadCommitted(ctx)
		if errors.Is(err, ErrNoCensusRecord) {
			return false, "the bucket holds no record", nil
		}
		if err != nil {
			return false, "", err
		}
		if ok, detail := want(read); !ok {
			return false, detail, nil
		}
		observations, mismatch, err := c.observe(ctx, read)
		committed, observed = read, observations
		return err == nil && mismatch == "", mismatch, err
	})
	c.rec.Observations = append(c.rec.Observations, observed...)
	if err != nil {
		return committed, err
	}
	return c.keepCommitted(ctx, committed)
}

// resets reads each listener's census reset counter.
func (c *censusCase) resets(ctx context.Context) (float64, error) {
	var sum float64
	for _, l := range c.Listeners {
		scrape, err := c.Scrape(ctx, l.InstanceID)
		if err != nil {
			return 0, fmt.Errorf("%s's scrape: %w", l.InstanceID, err)
		}
		c.rec.Resets = append(c.rec.Resets, CensusResetRead{InstanceID: l.InstanceID, At: c.Now(), Value: scrape.Resets})
		if !scrape.Resets.Present {
			return 0, fmt.Errorf("%s serves no %s", l.InstanceID, listenertest.CensusResetsSeries)
		}
		sum += *scrape.Resets.Value
	}
	return sum, nil
}

// stopAll reads every listener's census reset counter, its generation's last, then sends each
// SIGTERM and waits for its exit: its holds end with it.
func (c *censusCase) stopAll(ctx context.Context) error {
	if _, err := c.resets(ctx); err != nil {
		return err
	}
	for _, l := range c.Listeners {
		if err := c.mutate(MutationStop, l.InstanceID, "", func() error {
			if err := c.Processes.SIGTERM(ctx, l); err != nil {
				return err
			}
			_, err := c.Processes.Wait(ctx, l)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// startAll starts a new generation of every listener, with no local state, and waits for each;
// each new generation's census reset counter starts at 0, where the case begins following it.
func (c *censusCase) startAll(ctx context.Context) error {
	for i, old := range c.Listeners {
		instance := c.NextInstance(old)
		if err := c.mutate(MutationStart, instance, "", func() error {
			started, err := c.Processes.StartReplacement(ctx, old, instance)
			if err != nil {
				return err
			}
			c.Listeners[i] = started
			c.rec.ResetStarts = append(c.rec.ResetStarts, CensusResetStart{InstanceID: started.InstanceID, At: c.Now(), Value: presentSample(0), Started: true})
			return c.Processes.WaitReady(ctx, started)
		}); err != nil {
			return err
		}
	}
	return nil
}

// resetStarts reads the census reset counter of every listener running at the case's start, where
// the case begins following each.
func (c *censusCase) resetStarts(ctx context.Context) error {
	for _, l := range c.Listeners {
		scrape, err := c.Scrape(ctx, l.InstanceID)
		if err != nil {
			return fmt.Errorf("%s's scrape: %w", l.InstanceID, err)
		}
		c.rec.ResetStarts = append(c.rec.ResetStarts, CensusResetStart{InstanceID: l.InstanceID, At: c.Now(), Value: scrape.Resets})
	}
	return nil
}

// storedReads reads every listener's envoy_stream_messages_stored_total by family, with the
// frontier of the committed record the case read just before.
func (c *censusCase) storedReads(ctx context.Context, frontier uint64) error {
	for _, l := range c.Listeners {
		scrape, err := c.Scrape(ctx, l.InstanceID)
		if err != nil {
			return fmt.Errorf("%s's scrape: %w", l.InstanceID, err)
		}
		c.rec.StoredReads = append(c.rec.StoredReads, CensusStoredRead{InstanceID: l.InstanceID, At: c.Now(), Frontier: frontier, Stored: scrape.Stored})
	}
	return nil
}

// restart stops every listener, makes change while they are down, and starts them again, reading
// the stream's first sequence and creation time just before and just after the restart: a change
// of either the case did not make fails the row. Just before the start it reads the census
// durable, whose acknowledgement floor a surviving durable saved, and keeps that floor and the
// stream's first sequence as the restart's evidence (CensusCaseRestart). It answers the host time
// just before the start.
func (c *censusCase) restart(ctx context.Context, change func() error) (time.Time, error) {
	if err := c.stopAll(ctx); err != nil {
		return time.Time{}, err
	}
	if err := change(); err != nil {
		return time.Time{}, err
	}
	saved, err := c.pin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	before, err := c.bounds(ctx)
	if err != nil {
		return time.Time{}, err
	}
	startedAt := c.Now()
	c.rec.Restart = &CensusCaseRestart{FirstSeq: before.FirstSeq, StartedAt: startedAt}
	if saved.Found {
		c.rec.Restart.SavedFloor = new(saved.AckFloorStream)
	}
	if err := c.startAll(ctx); err != nil {
		return time.Time{}, err
	}
	after, err := c.bounds(ctx)
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case !after.Created.Equal(before.Created):
		return time.Time{}, fmt.Errorf("the stream was made anew across the restart, created %s and then %s, a change the case did not make",
			before.Created.Format(time.RFC3339Nano), after.Created.Format(time.RFC3339Nano))
	case after.FirstSeq != before.FirstSeq:
		return time.Time{}, fmt.Errorf("the stream's first sequence moved from %d to %d across the restart, a retention change the case did not make", before.FirstSeq, after.FirstSeq)
	}
	return startedAt, nil
}

// finalObservation takes the case's final observation: once want accepts the committed record,
// all counted work committed, the stream's bounds are read as the case's fence, every listener
// holds before its next fetch and each serves that record. The hold ends at finalStop.
func (c *censusCase) finalObservation(ctx context.Context, want func(CensusCommitted) (bool, string)) (CensusCommitted, *CensusCaseHold, error) {
	if _, err := c.committedUntil(ctx, "the counted work committed", want); err != nil {
		return CensusCommitted{}, nil, err
	}
	fence, err := c.bounds(ctx)
	if err != nil {
		return CensusCommitted{}, nil, err
	}
	c.rec.Fence = &fence
	hold, err := c.holdAll(ctx)
	if err != nil {
		return CensusCommitted{}, nil, err
	}
	committed, err := c.current(ctx, "the final observation", want)
	return committed, hold, err
}

// finalStop stops every listener cleanly, which ends hold.
func (c *censusCase) finalStop(ctx context.Context, hold *CensusCaseHold) error {
	if err := c.stopAll(ctx); err != nil {
		return err
	}
	return c.endHold(hold)
}

// stableProfile is C0: the census holder, its durable and its record stay stable across the
// scripted set and the profile. It changes nothing.
func (c *censusCase) stableProfile(ctx context.Context) error {
	if c.Profile == nil {
		return errors.New("C0 has no profile to run")
	}
	if err := c.resetStarts(ctx); err != nil {
		return err
	}
	before, err := c.committed(ctx)
	if err != nil {
		return fmt.Errorf("the committed record before the profile: %w", err)
	}
	if err := c.storedReads(ctx, before.Frontier); err != nil {
		return err
	}
	pinBefore, err := c.pin(ctx)
	if err != nil {
		return err
	}
	resetsBefore, err := c.resets(ctx)
	if err != nil {
		return err
	}
	if err := c.step("profile", "", "", false, func() error { return c.Profile(ctx) }); err != nil {
		return err
	}
	after, err := c.current(ctx, "every listener current after the profile", func(CensusCommitted) (bool, string) { return true, "" })
	if err != nil {
		return err
	}
	pinAfter, err := c.pin(ctx)
	if err != nil {
		return err
	}
	resetsAfter, err := c.resets(ctx)
	if err != nil {
		return err
	}
	if err := c.storedReads(ctx, after.Frontier); err != nil {
		return err
	}
	fence, err := c.bounds(ctx)
	if err != nil {
		return err
	}
	c.rec.Fence = &fence
	if !after.sameSegment(before) {
		c.problem("the census record's segment changed across the profile: stream %s, incarnation %s, baseline %d at %s, then %s, %s, %d at %s",
			before.StreamIdentity, before.BucketIncarnation.Format(time.RFC3339Nano), before.BaselineSequence, before.BaselineWrittenAt.Format(time.RFC3339Nano),
			after.StreamIdentity, after.BucketIncarnation.Format(time.RFC3339Nano), after.BaselineSequence, after.BaselineWrittenAt.Format(time.RFC3339Nano))
	}
	if pinAfter.PinnedClient != pinBefore.PinnedClient || !pinAfter.Created.Equal(pinBefore.Created) {
		c.problem("the census holder or durable changed across the profile: %+v, then %+v", pinBefore, pinAfter)
	}
	if resetsAfter != resetsBefore {
		c.problem("the census resets moved from %v to %v across the profile, an unproved reset", resetsBefore, resetsAfter)
	}
	return nil
}

// storedRowEligibility is C1: each fixture registers normally, each excluded fixture's older row
// is seeded, the exception subject joins the private test stream, both tagged listeners report
// each fixture's cached row and judgment, the counts are declared, and only then is each subject
// published.
func (c *censusCase) storedRowEligibility(ctx context.Context) error {
	fixtures := C1Fixtures(c.ControllerLane)
	e := &EligibilityEvidence{Fixtures: fixtures, SeededSHA256: map[string]string{}, Readiness: []EligibilityReadiness{}, Published: []EligibilityPublish{}}
	c.rec.Eligibility = e
	at := c.Listeners[0].InstanceID
	for _, f := range fixtures {
		if err := c.mutate(MutationRegister, at, f.SessionID, func() error {
			return c.Register(ctx, at, CaseRegistration{SessionID: f.SessionID, SelfSubscribed: true, Topics: []string{f.RegisterTopic}})
		}); err != nil {
			return err
		}
	}
	for _, f := range fixtures {
		if len(f.RowTopics) == 0 {
			continue
		}
		row, ok, err := c.Stream.InterestRow(ctx, f.SessionID)
		switch {
		case err != nil:
			return fmt.Errorf("%s's row: %w", f.SessionID, err)
		case !ok:
			return fmt.Errorf("%s has no row after its registration", f.SessionID)
		}
		row.Topics = append(slices.Clone(row.Topics), f.RowTopics...)
		if err := c.mutate(MutationPutInterestRow, "", f.SessionID, func() error {
			value, err := c.Stream.PutInterestRow(ctx, row)
			sum := sha256.Sum256(value)
			e.SeededSHA256[f.SessionID] = hex.EncodeToString(sum[:])
			return err
		}); err != nil {
			return err
		}
	}
	var err error
	if e.PrivateBefore, err = c.Stream.PrivateStream(ctx); err != nil {
		return fmt.Errorf("the private test stream: %w", err)
	}
	if err := c.mutate(MutationAddSubject, "", eligibilityExceptionSubject, func() error {
		return c.Stream.AddPrivateSubject(ctx, eligibilityExceptionSubject)
	}); err != nil {
		return err
	}
	if e.PrivateAfter, err = c.Stream.PrivateStream(ctx); err != nil {
		return fmt.Errorf("the private test stream: %w", err)
	}
	if !slices.Contains(e.PrivateAfter.Subjects, eligibilityExceptionSubject) || e.PrivateAfter.Retention != e.PrivateBefore.Retention || e.PrivateAfter.Storage != e.PrivateBefore.Storage {
		return fmt.Errorf("the private test stream after the subject's add is %+v, before %+v: want the subject added with its retention and storage kept", e.PrivateAfter, e.PrivateBefore)
	}
	for _, l := range c.Listeners {
		for _, f := range fixtures {
			var ready listenertest.RecipientRow
			if err := c.until(ctx, fmt.Sprintf("%s's report of %s", l.InstanceID, f.SessionID), func() (bool, string, error) {
				report, err := c.Control.RecipientRowObserved(ctx, l.InstanceID, f.SessionID, f.Subject)
				if err != nil {
					return false, "", err
				}
				ready = report
				why := eligibilityPremise(f, report, e.SeededSHA256[f.SessionID])
				return why == "", why, nil
			}); err != nil {
				return err
			}
			e.Readiness = append(e.Readiness, EligibilityReadiness{Instance: l.InstanceID, At: c.Now(), Report: ready})
		}
	}
	e.Declared, e.DeclaredAt = slices.Clone(fixtures), c.Now()
	var subjects []string
	for _, f := range fixtures {
		if !slices.Contains(subjects, f.Subject) {
			subjects = append(subjects, f.Subject)
		}
	}
	for _, subject := range subjects {
		family := bus.SubjectFamily(subject)
		if e.FirstMetricReadAt == nil {
			e.FirstMetricReadAt = new(c.Now())
		}
		before, err := c.sessionRecipients(ctx, family)
		if err != nil {
			return err
		}
		var seq uint64
		if err := c.mutate(MutationPublish, "", subject, func() error {
			var err error
			seq, err = c.Stream.Publish(ctx, subject, fmt.Appendf(nil, "census case %s %s", c.Case, subject))
			e.Published = append(e.Published, EligibilityPublish{Subject: subject, StreamSeq: seq, At: c.Now()})
			return err
		}); err != nil {
			return err
		}
		if _, err := c.committedUntil(ctx, "the census's count of the message on "+subject, covering(seq)); err != nil {
			return err
		}
		after, err := c.sessionRecipients(ctx, family)
		if err != nil {
			return err
		}
		e.Messages = append(e.Messages, EligibilityMessage{Subject: subject, StreamSeq: seq, Family: family,
			CountDelta: new(after.Count - before.Count), SumDelta: new(after.Sum - before.Sum)})
	}
	fence, err := c.bounds(ctx)
	if err != nil {
		return err
	}
	c.rec.Fence = &fence
	return nil
}

// sessionRecipients is the count and the sum of envoy_stream_message_recipients of kind session in
// family, summed over every listener: each listener's census observes the messages it counted.
func (c *censusCase) sessionRecipients(ctx context.Context, family string) (RecipientTotals, error) {
	var total RecipientTotals
	for _, l := range c.Listeners {
		scrape, err := c.Scrape(ctx, l.InstanceID)
		if err != nil {
			return RecipientTotals{}, fmt.Errorf("%s's scrape: %w", l.InstanceID, err)
		}
		t, ok := scrape.SessionRecipients[family]
		if !ok {
			return RecipientTotals{}, fmt.Errorf("%s serves no envoy_stream_message_recipients of the family %s and the kind session", l.InstanceID, family)
		}
		total.Count, total.Sum = total.Count+t.Count, total.Sum+t.Sum
	}
	return total, nil
}

// eligibilityPremise is why report does not yet show f's premise, "" once it does: the cached row
// is the row the harness stored, by its hash; an excluded fixture's older topics each match the
// subject while the row's judgment and the known-session record both leave it out and the
// recipient walk does not visit it; a positive control's judgment keeps it, its filter takes the
// subject and the walk visits it.
func eligibilityPremise(f EligibilityFixture, report listenertest.RecipientRow, seeded string) string {
	switch {
	case report.Row == nil:
		return "no cached row"
	case seeded != "" && report.RowSHA256 != seeded:
		return fmt.Sprintf("the cached row's hash %s is not the stored row's %s", report.RowSHA256, seeded)
	case report.RowKeeps == nil || report.KnownKeeps == nil || report.Counted == nil:
		return "the report holds no judgment of the subject"
	}
	if f.Expected == 0 {
		for _, topic := range f.RowTopics {
			if !matchAPISubjectTokens(strings.Split(topic, "."), strings.Split(f.Subject, ".")) {
				return fmt.Sprintf("the older topic %s does not match %s", topic, f.Subject)
			}
		}
		switch {
		case *report.KnownKeeps:
			return "the known-session record keeps the excluded fixture, a path that admits it again"
		case *report.RowKeeps || *report.Counted:
			return "the stored row's filter does not exclude the fixture"
		}
		return ""
	}
	switch {
	case !*report.RowKeeps && !*report.KnownKeeps:
		return "the judgment does not keep the positive control"
	case !*report.Counted:
		return "the recipient walk does not visit the positive control"
	case !slices.Contains(report.Filter, f.Subject):
		return fmt.Sprintf("the filter %v does not take %s", report.Filter, f.Subject)
	}
	return ""
}

// recordOnlyLoss is C3: a batch under holds counted with its removal; the bucket alone deleted
// with the listeners down and a retained message below the census durable's floor removed; a new
// record from that floor with one reset and U = 0; another batch above the new floor counted
// with U = 1.
func (c *censusCase) recordOnlyLoss(ctx context.Context) error {
	if err := c.resetStarts(ctx); err != nil {
		return err
	}
	before, err := c.committed(ctx)
	if err != nil {
		return fmt.Errorf("C3 starts after a committed batch: %w", err)
	}
	first, err := c.batch(ctx, "first_batch")
	if err != nil {
		return err
	}
	settled, err := c.current(ctx, "the first batch counted with its removal", func(r CensusCommitted) (bool, string) {
		if ok, why := covering(first...)(r); !ok {
			return false, why
		}
		if !r.sameSegment(before) || r.CommittedUncounted != before.CommittedUncounted+1 {
			return false, fmt.Sprintf("U is %d in its segment, want %d", r.CommittedUncounted, before.CommittedUncounted+1)
		}
		return true, ""
	})
	if err != nil {
		return err
	}
	if _, err := c.resets(ctx); err != nil {
		return err
	}
	floor, err := c.pin(ctx)
	if err != nil {
		return err
	}
	if !floor.Found || floor.AckFloorStream < first[2] {
		return fmt.Errorf("the census durable's floor %+v has not passed the first batch's last %d", floor, first[2])
	}
	below := first[0]
	stoppedAt, err := c.restart(ctx, func() error {
		if err := c.mutate(MutationDeleteBucket, "", "", func() error { return c.Stream.DeleteCensusBucket(ctx) }); err != nil {
			return err
		}
		return c.remove(ctx, below)
	})
	if err != nil {
		return err
	}
	c.rec.Identities["below_floor_removed"] = []uint64{below}
	marker, err := c.publish(ctx, 1, "marker")
	if err != nil {
		return err
	}
	c.rec.Identities["marker"] = marker
	fresh, err := c.committedUntil(ctx, "the new record of the record-only loss", func(r CensusCommitted) (bool, string) {
		if r.BucketIncarnation.Equal(settled.BucketIncarnation) {
			return false, "the record is still the old incarnation's"
		}
		return covering(marker...)(r)
	})
	if err != nil {
		return err
	}
	switch {
	case fresh.BaselineSequence != floor.AckFloorStream:
		c.problem("the new record's baseline is %d, want the saved floor %d", fresh.BaselineSequence, floor.AckFloorStream)
	case fresh.CommittedUncounted != 0:
		c.problem("the new record's U is %d, want 0: the removal below the floor counts nothing", fresh.CommittedUncounted)
	case fresh.BaselineWrittenAt.Before(stoppedAt):
		c.problem("the new record's writer time %s is before the restart at %s", fresh.BaselineWrittenAt.Format(time.RFC3339Nano), stoppedAt.Format(time.RFC3339Nano))
	}
	if sum, err := c.resets(ctx); err != nil {
		return err
	} else if sum != 1 {
		c.problem("the new generations' census resets sum to %v, want the one winner's 1", sum)
	}
	second, err := c.batch(ctx, "second_batch")
	if err != nil {
		return err
	}
	if second[0] <= fresh.BaselineSequence {
		c.problem("the second batch %v is not above the new floor %d", second, fresh.BaselineSequence)
	}
	_, hold, err := c.finalObservation(ctx, func(r CensusCommitted) (bool, string) {
		if ok, why := covering(second...)(r); !ok {
			return false, why
		}
		if !r.sameSegment(fresh) || r.CommittedUncounted != 1 {
			return false, fmt.Sprintf("U is %d in the new segment, want 1", r.CommittedUncounted)
		}
		return true, ""
	})
	if err != nil {
		return err
	}
	return c.finalStop(ctx, hold)
}

// fullErasure is C4: a completed segment with U > 0; 300 fixtures appended and counted; the bucket
// and the census durable deleted with the listeners down, a prefix removed that leaves 258 counted
// fixtures, seven fresh messages added and the fourth removed unread; the new segment counts the
// 258 and six fresh once from the stream's first sequence, U = 1, with no reset.
func (c *censusCase) fullErasure(ctx context.Context) error {
	if err := c.resetStarts(ctx); err != nil {
		return err
	}
	before, err := c.committed(ctx)
	if err != nil {
		return fmt.Errorf("C4 starts from a completed segment: %w", err)
	}
	if before.CommittedUncounted == 0 {
		return errors.New("C4 starts from a completed segment with U > 0, and U is 0")
	}
	fixtures, err := c.publish(ctx, fullErasureFixtures, "fixture")
	if err != nil {
		return err
	}
	if _, err := c.committedUntil(ctx, "the fixtures counted", func(r CensusCommitted) (bool, string) {
		if !r.sameSegment(before) {
			return false, "the segment changed"
		}
		return covering(fixtures...)(r)
	}); err != nil {
		return err
	}
	retained := fixtures[fullErasureFixtures-fullErasureRetained:]
	var fresh []uint64
	if _, err := c.restart(ctx, func() error {
		if err := c.mutate(MutationDeleteBucket, "", "", func() error { return c.Stream.DeleteCensusBucket(ctx) }); err != nil {
			return err
		}
		if err := c.mutate(MutationDeleteConsumer, "", "", func() error { return c.Stream.DeleteCensusConsumer(ctx) }); err != nil {
			return err
		}
		held, err := c.bounds(ctx)
		if err != nil {
			return err
		}
		if err := c.mutate(MutationPurgePrefix, "", fmt.Sprint(retained[0]), func() error { return c.Stream.PurgeBelow(ctx, retained[0]) }); err != nil {
			return err
		}
		b, err := c.bounds(ctx)
		if err != nil {
			return err
		}
		if b.FirstSeq != retained[0] {
			return fmt.Errorf("the stream's first sequence after the prefix removal is %d, want the first retained fixture %d", b.FirstSeq, retained[0])
		}
		// The stream's first sequence above them proves the removal of every sequence the stream
		// held below the first retained fixture: the purged fixtures and any message before them.
		var purged []uint64
		for s := max(held.FirstSeq, 1); s < retained[0]; s++ {
			purged = append(purged, s)
		}
		if err := c.proveRemovals(ctx, purged, RemovalFirstSequence, RemovalAnswerBelowFirst, b.Raw); err != nil {
			return err
		}
		if fresh, err = c.publish(ctx, fullErasureFresh, "fresh"); err != nil {
			return err
		}
		return c.remove(ctx, fresh[3])
	}); err != nil {
		return err
	}
	c.rec.Identities["retained"] = slices.Clone(retained)
	c.rec.Identities["purged"] = slices.Clone(fixtures[:fullErasureFixtures-fullErasureRetained])
	c.rec.Identities["fresh"] = slices.Concat(fresh[:3], fresh[4:])
	c.rec.Identities["fresh_removed"] = []uint64{fresh[3]}
	counted := slices.Concat(retained, c.rec.Identities["fresh"])
	segment, err := c.committedUntil(ctx, "the new segment's coverage", func(r CensusCommitted) (bool, string) {
		if r.BucketIncarnation.Equal(before.BucketIncarnation) {
			return false, "the record is still the old incarnation's"
		}
		return covering(counted...)(r)
	})
	if err != nil {
		return err
	}
	switch {
	case segment.BaselineSequence != retained[0]:
		c.problem("the new segment's baseline is %d, want the stream's first sequence %d", segment.BaselineSequence, retained[0])
	case segment.CommittedUncounted != 1:
		c.problem("the new segment's U is %d, want 1 for the fresh interior removal alone", segment.CommittedUncounted)
	}
	if sum, err := c.resets(ctx); err != nil {
		return err
	} else if sum != 0 {
		c.problem("the new generations' census resets sum to %v, want none after a full erasure", sum)
	}
	_, hold, err := c.finalObservation(ctx, func(r CensusCommitted) (bool, string) {
		if !r.sameSegment(segment) {
			return false, "the segment changed"
		}
		return covering(counted...)(r)
	})
	if err != nil {
		return err
	}
	return c.finalStop(ctx, hold)
}

// sameSequenceNewTime is C5: a full erasure with no stream message removed; the new record names
// the same baseline sequence and a later real writer time within the host bracket [T1, T2], T1 just
// before the restart and T2 just after both listeners serve the new baseline.
func (c *censusCase) sameSequenceNewTime(ctx context.Context) error {
	if err := c.resetStarts(ctx); err != nil {
		return err
	}
	before, err := c.committed(ctx)
	if err != nil {
		return fmt.Errorf("C5 starts from a completed segment: %w", err)
	}
	b, err := c.bounds(ctx)
	if err != nil {
		return err
	}
	if b.FirstSeq != before.BaselineSequence {
		return fmt.Errorf("the segment's baseline %d is not the stream's first sequence %d, so a full erasure cannot keep its sequence", before.BaselineSequence, b.FirstSeq)
	}
	t1, err := c.restart(ctx, func() error {
		if err := c.mutate(MutationDeleteBucket, "", "", func() error { return c.Stream.DeleteCensusBucket(ctx) }); err != nil {
			return err
		}
		return c.mutate(MutationDeleteConsumer, "", "", func() error { return c.Stream.DeleteCensusConsumer(ctx) })
	})
	if err != nil {
		return err
	}
	after, hold, err := c.finalObservation(ctx, func(r CensusCommitted) (bool, string) {
		if r.BucketIncarnation.Equal(before.BucketIncarnation) {
			return false, "the record is still the old incarnation's"
		}
		return covering(b.LastSeq)(r)
	})
	if err != nil {
		return err
	}
	t2 := c.Now()
	c.rec.HostBracket = &HostBracket{T1: t1, T2: t2}
	switch {
	case after.BaselineSequence != before.BaselineSequence:
		c.problem("the new baseline sequence is %d, want the same %d", after.BaselineSequence, before.BaselineSequence)
	case !after.BaselineWrittenAt.After(before.BaselineWrittenAt):
		c.problem("the new writer time %s is not after the old %s", after.BaselineWrittenAt.Format(time.RFC3339Nano), before.BaselineWrittenAt.Format(time.RFC3339Nano))
	case after.BaselineWrittenAt.Before(t1) || after.BaselineWrittenAt.After(t2):
		c.problem("the new writer time %s lies outside the host bracket [%s, %s]", after.BaselineWrittenAt.Format(time.RFC3339Nano), t1.Format(time.RFC3339Nano), t2.Format(time.RFC3339Nano))
	}
	return c.finalStop(ctx, hold)
}
