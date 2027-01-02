package delivery

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	githubapitest "github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The skew test of the default-branch envelope, TestADefaultBranchEditFedToTheOldConsumerEndsNoAuthority,
// has two halves with one name. This half runs on this build: GitHub's repository edit that changes
// the default branch goes through the listener's handler (webhook.GitHubHandler) to the stream, and
// this build's intake takes it from the durable this build creates. The other half is not in this
// package: the checks copy it into a worktree of main 3218520 and run it there, where main's intake
// takes the same stored messages, once from the durable main's build creates (generation 5) and once
// from the durable this build created, which main's build keeps (takeOverConfig). This half hands the
// listener's stored messages, exactly as the stream holds them, and this build's durable to that half
// through the file that defaultBranchSkewHandoffVar names. It writes the file before it checks
// anything, so the other half runs on what this build does, right or wrong.
const defaultBranchSkewHandoffVar = "DISPATCH_DEFAULT_BRANCH_SKEW_HANDOFF"

const (
	defaultBranchSkewSecret       = "default-branch-skew-fixture"
	defaultBranchSkewInstallation = 77
	// defaultBranchSkewMainsGeneration is the generation main 3218520 stamps on the delivery durable
	// (intake.go consumerConfigGeneration). A build keeps a deployed config whose generation is above
	// its own (takeover_start.go takeOverConfig), filters included.
	defaultBranchSkewMainsGeneration = 5
	defaultBranchSkewEditRole        = "default_branch_edit"
	defaultBranchSkewControlRole     = "control_rename"
)

// defaultBranchSkewHandoff is what this half hands to the half that runs on main's code.
type defaultBranchSkewHandoff struct {
	Durable    defaultBranchSkewDurable    `json:"durable"`
	Deliveries []defaultBranchSkewDelivery `json:"deliveries"`
}

// defaultBranchSkewDurable is the config of the delivery durable that a build's intake bound, as
// the server reports it, without the server's own metadata.
type defaultBranchSkewDurable struct {
	FilterSubject  string            `json:"filter_subject,omitempty"`
	FilterSubjects []string          `json:"filter_subjects,omitempty"`
	AckPolicy      natsgo.AckPolicy  `json:"ack_policy"`
	AckWait        time.Duration     `json:"ack_wait"`
	MaxAckPending  int               `json:"max_ack_pending"`
	Metadata       map[string]string `json:"metadata"`
}

// defaultBranchSkewDelivery is one GitHub delivery and each message the listener stored on a
// GitHub subject for it. The edit is GitHub's repository edit that changes the default branch; the
// control is GitHub's rename of another repository, an authority envelope that each release's
// consumer ends the authority of.
type defaultBranchSkewDelivery struct {
	Role         string                     `json:"role"`
	Delivery     string                     `json:"delivery"`
	Repository   string                     `json:"repository"`
	RepositoryID int64                      `json:"repository_id"`
	Messages     []defaultBranchSkewMessage `json:"messages"`
}

type defaultBranchSkewMessage struct {
	Subject string        `json:"subject"`
	Header  natsgo.Header `json:"header,omitempty"`
	Data    []byte        `json:"data"`
	seq     uint64
}

// TestADefaultBranchEditFedToTheOldConsumerEndsNoAuthority, in this half: the listener of this
// build stores GitHub's default-branch edit of acme/widgets on its own subject kind,
// notifications.github.acme.widgets.repository_default_branch, which no filter of main's durable
// names (main intake.go githubIntakeSubjects), and not on the repository subject that main's consumer ends
// authority on (main intake.go). This build's intake takes it and records a clear of the
// repository's stored facts by its id and its name, and does nothing else: no generation moves, no
// github_repository.invalidated is appended, no merge window row is written, and GitHub is asked
// nothing. This build's durable takes the new subject at a generation above main's, so main's build
// keeps it. The control, GitHub's rename of acme/gadgets, goes the same way and ends that
// repository's authority, which shows the harness sees an authority end.
func TestADefaultBranchEditFedToTheOldConsumerEndsNoAuthority(t *testing.T) {
	t.Parallel()
	captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	edit := defaultBranchSkewDelivery{Role: defaultBranchSkewEditRole, Delivery: uuid.NewString(), Repository: "acme/widgets", RepositoryID: 3130}
	control := defaultBranchSkewDelivery{Role: defaultBranchSkewControlRole, Delivery: uuid.NewString(), Repository: "acme/gadgets", RepositoryID: 3131}
	for _, d := range []defaultBranchSkewDelivery{edit, control} {
		githubtest.SeedGeneration(t, pool, d.Repository, d.RepositoryID)
	}
	editedBefore, controlBefore := githubtest.Generation(t, pool, edit.Repository), githubtest.Generation(t, pool, control.Repository)
	var requests atomic.Int32
	client := newAppClient(t, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
	natsClient := intakeTestClient(t)
	in := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.windowRepos = []string{edit.Repository}
	startIntake(t, in)
	bound := awaitPushBound(t, natsClient, "", "setup: this build's intake never bound its delivery durable")
	durable := defaultBranchSkewDurableOf(bound.Config)

	listener := webhook.GitHubHandler(defaultBranchSkewSecret, "@legion", "", natsClient, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(true), webhook.WithRepositoryCache(true))
	for _, d := range []*defaultBranchSkewDelivery{&edit, &control} {
		before := streamLastSeq(t, natsClient)
		defaultBranchSkewPost(t, listener, *d)
		d.Messages = defaultBranchSkewStored(t, natsClient, before, streamLastSeq(t, natsClient))
	}
	defaultBranchSkewHandOff(t, defaultBranchSkewHandoff{Durable: durable, Deliveries: []defaultBranchSkewDelivery{edit, control}})

	owner, name, _ := strings.Cut(edit.Repository, "/")
	ownKind := contracts.GithubSubject(owner, name, contracts.GitHubRepositoryDefaultBranchKind)
	if got := defaultBranchSkewRepositorySubjects(edit); !slices.Equal(got, []string{ownKind}) {
		t.Fatalf("the listener stored GitHub's default-branch edit of %s on %q, want on %s alone, a subject kind that no filter of main's durable names",
			edit.Repository, got, ownKind)
	}
	if generation := bus.MetadataGeneration(durable.Metadata, consumerGenerationKey); !defaultBranchSkewTakes(durable.filters(), ownKind) ||
		generation <= defaultBranchSkewMainsGeneration {
		t.Errorf("this build bound its durable with filters %v at generation %d; want a filter that takes %s, at a generation above main's %d, so that main's build keeps the durable and its filter",
			durable.filters(), generation, ownKind, defaultBranchSkewMainsGeneration)
	}
	controlMessage := defaultBranchSkewControlMessage(t, control)
	defaultBranchSkewAwaitControl(t, pool, natsClient, control.Repository, controlBefore, controlMessage.seq)

	if got, want := defaultBranchSkewClears(t, pool, edit), []string{"id " + strconv.FormatInt(edit.RepositoryID, 10), "name " + edit.Repository}; !slices.Equal(got, want) {
		t.Errorf("this build's consumer recorded the clears %q of %s and of every repository, want %q",
			got, edit.Repository, want)
	}
	if effects := defaultBranchSkewEffects(t, pool, edit.Delivery); !slices.Equal(effects, []string{effectRepositoryDefaultBranch}) {
		t.Errorf("this build's consumer applied %q for GitHub's default-branch edit of %s (delivery %s), want %s alone",
			effects, edit.Repository, edit.Delivery, effectRepositoryDefaultBranch)
	}
	defaultBranchSkewEndedNothing(t, pool, edit, control, editedBefore)
	if sent := requests.Load(); sent != 0 {
		t.Errorf("this build's intake sent %d GitHub requests for the two deliveries, want none", sent)
	}
	if _, err := client.Installation(ctx, "acme", "widgets"); err == nil || requests.Load() == 0 {
		t.Fatalf("setup: the control request through the intake's GitHub client: error %v, %d requests counted; want its refusal, counted",
			err, requests.Load())
	}
	defaultBranchSkewDurableKept(t, natsClient, bound, durable, edit, control)
}

// defaultBranchSkewPost sends d to the listener's handler as GitHub sends it, signed.
func defaultBranchSkewPost(t *testing.T, listener http.Handler, d defaultBranchSkewDelivery) {
	t.Helper()
	owner, name, _ := strings.Cut(d.Repository, "/")
	body := map[string]any{
		"repository": map[string]any{"id": d.RepositoryID, "name": name, "full_name": d.Repository,
			"owner": map[string]any{"login": owner}, "default_branch": "main", "private": false},
		"installation": map[string]any{"id": defaultBranchSkewInstallation},
		"sender":       map[string]any{"login": "octocat", "id": 1, "type": "User"},
	}
	if d.Role == defaultBranchSkewEditRole {
		body["action"], body["changes"] = "edited", map[string]any{"default_branch": map[string]any{"from": "master"}}
	} else {
		body["action"], body["changes"] = "renamed", map[string]any{"repository": map[string]any{"name": map[string]any{"from": "gizmos"}}}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("setup: encode GitHub's %s delivery: %v", d.Role, err)
	}
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(raw))
	request.Header.Set("X-GitHub-Event", "repository")
	request.Header.Set("X-GitHub-Delivery", d.Delivery)
	signature := hmac.New(sha256.New, []byte(defaultBranchSkewSecret))
	_, _ = signature.Write(raw)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	answer := httptest.NewRecorder()
	listener.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		t.Fatalf("the listener answered GitHub's %s delivery of %s with %d %q, want 200",
			d.Role, d.Repository, answer.Code, answer.Body.String())
	}
}

// defaultBranchSkewStored reads each message the stream stored on a GitHub subject at the sequences
// after through through, as the stream holds it.
func defaultBranchSkewStored(t *testing.T, natsClient *envoybustest.Client, after, through uint64) []defaultBranchSkewMessage {
	t.Helper()
	var stored []defaultBranchSkewMessage
	for seq := after + 1; seq <= through; seq++ {
		msg, err := natsClient.JS().GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatalf("setup: read the message the stream stored at sequence %d: %v", seq, err)
		}
		if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
			stored = append(stored, defaultBranchSkewMessage{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, seq: seq})
		}
	}
	return stored
}

func defaultBranchSkewHandOff(t *testing.T, handoff defaultBranchSkewHandoff) {
	t.Helper()
	path := os.Getenv(defaultBranchSkewHandoffVar)
	if path == "" {
		return
	}
	encoded, err := json.MarshalIndent(handoff, "", "  ")
	if err != nil {
		t.Fatalf("setup: encode the handoff to main's half: %v", err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatalf("setup: write the handoff to main's half at %s: %v", path, err)
	}
}

func defaultBranchSkewDurableOf(config natsgo.ConsumerConfig) defaultBranchSkewDurable {
	return defaultBranchSkewDurable{
		FilterSubject: config.FilterSubject, FilterSubjects: slices.Clone(config.FilterSubjects),
		AckPolicy: config.AckPolicy, AckWait: config.AckWait, MaxAckPending: config.MaxAckPending,
		Metadata: bus.OwnMetadata(config.Metadata, 0),
	}
}

func (d defaultBranchSkewDurable) filters() []string {
	if len(d.FilterSubjects) > 0 {
		return d.FilterSubjects
	}
	return []string{d.FilterSubject}
}

func (d defaultBranchSkewDurable) same(other defaultBranchSkewDurable) bool {
	return d.FilterSubject == other.FilterSubject && slices.Equal(d.FilterSubjects, other.FilterSubjects) &&
		d.Metadata[consumerGenerationKey] == other.Metadata[consumerGenerationKey] && d.AckPolicy == other.AckPolicy &&
		d.AckWait == other.AckWait && d.MaxAckPending == other.MaxAckPending
}

// defaultBranchSkewTakes reports whether a durable with filters takes a message stored on subject.
func defaultBranchSkewTakes(filters []string, subject string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool { return filter != "" && bus.SubjectContains(filter, subject) })
}

// defaultBranchSkewRepositorySubjects is the subjects of d's messages that name a repository and a
// kind (five tokens or more), which a delivery durable's filter can take; the repository cache
// subject, notifications.github.repository_cache, names neither.
func defaultBranchSkewRepositorySubjects(d defaultBranchSkewDelivery) []string {
	var subjects []string
	for _, m := range d.Messages {
		if len(strings.Split(m.Subject, ".")) >= 5 {
			subjects = append(subjects, m.Subject)
		}
	}
	return subjects
}

// defaultBranchSkewControlMessage is the one message the listener stored on the control
// repository's authority subject.
func defaultBranchSkewControlMessage(t *testing.T, control defaultBranchSkewDelivery) defaultBranchSkewMessage {
	t.Helper()
	owner, name, _ := strings.Cut(control.Repository, "/")
	want := contracts.GithubSubject(owner, name, contracts.GitHubAuthorityKindRepository)
	var found []defaultBranchSkewMessage
	for _, m := range control.Messages {
		if m.Subject == want {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		t.Fatalf("setup: the listener stored %d messages on %s for the control, GitHub's rename of %s, want 1: %q",
			len(found), want, control.Repository, defaultBranchSkewRepositorySubjects(control))
	}
	return found[0]
}

// defaultBranchSkewAwaitControl waits until the control ended the authority of its repository and
// the durable is acknowledged through the control's message, with none awaiting acknowledgement.
// The stream stored every message of the edit before the control's, so each of them was
// acknowledged by then, or never delivered.
func defaultBranchSkewAwaitControl(t *testing.T, pool *store.Pool, natsClient *envoybustest.Client, repository string, before int64, seq uint64) {
	t.Helper()
	var (
		generation int64
		info       *natsgo.ConsumerInfo
		err        error
	)
	waitFor(t, func() bool {
		generation = githubtest.Generation(t, pool, repository)
		info, err = natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return generation > before && err == nil && info.AckFloor.Stream >= seq && info.NumAckPending == 0
	}, func() string {
		state := fmt.Sprint(err)
		if info != nil {
			state = fmt.Sprintf("acknowledged through stream sequence %d with %d awaiting acknowledgement", info.AckFloor.Stream, info.NumAckPending)
		}
		return fmt.Sprintf("setup: the control, GitHub's rename of %s stored at stream sequence %d, left its generation at %d (seeded %d) and the durable %s; a harness that shows no authority end shows nothing of the edit",
			repository, seq, generation, before, state)
	})
}

// defaultBranchSkewEndedNothing checks that the edit ended no authority and wrote no merge window
// row, where the control ended its repository's authority alone.
func defaultBranchSkewEndedNothing(t *testing.T, pool *store.Pool, edit, control defaultBranchSkewDelivery, editedBefore int64) {
	t.Helper()
	if effects := defaultBranchSkewEffects(t, pool, control.Delivery); !slices.Contains(effects, effectGitHubAuthority) {
		t.Fatalf("setup: the control's delivery %s holds the effects %q, want %s among them; a read that misses it shows nothing of the edit's",
			control.Delivery, effects, effectGitHubAuthority)
	}
	if got := githubtest.Generation(t, pool, edit.Repository); got != editedBefore {
		t.Errorf("the consumer moved the generation of %s from %d to %d after the listener's messages for GitHub's default-branch edit: it ended that repository's authority",
			edit.Repository, editedBefore, got)
	}
	controlID := strconv.FormatInt(control.RepositoryID, 10)
	if invalidated := invalidatedEvents(t, t.Context(), pool); len(invalidated) != 1 ||
		!slices.Equal(invalidated[0].payload.RepositoryIDs, []string{controlID}) || invalidated[0].payload.EveryRepository {
		t.Errorf("the consumer appended the github_repository.invalidated events %+v, want the control's alone, naming %s",
			invalidated, controlID)
	}
	if positions, gaps := defaultBranchSkewWindowRows(t, pool); positions != 0 || gaps != 0 {
		t.Errorf("the consumer wrote %d merge window positions and %d merge window gaps, want none for %s, a merge window repository",
			positions, gaps, edit.Repository)
	}
}

// defaultBranchSkewDurableKept checks that the durable kept the config it was bound with through
// the run, and delivered exactly the stored messages that its filters take.
func defaultBranchSkewDurableKept(t *testing.T, natsClient *envoybustest.Client, bound *natsgo.ConsumerInfo, durable defaultBranchSkewDurable, deliveries ...defaultBranchSkewDelivery) {
	t.Helper()
	after, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("setup: read the delivery durable after the run: %v", err)
	}
	if kept := defaultBranchSkewDurableOf(after.Config); !kept.same(durable) || after.Config.DeliverSubject != bound.Config.DeliverSubject ||
		!after.Created.Equal(bound.Created) {
		t.Errorf("the delivery durable changed during the run: filters %v at generation %q, deliver subject %s created %s; it was bound with %v at %q, %s created %s",
			kept.filters(), kept.Metadata[consumerGenerationKey], after.Config.DeliverSubject, after.Created,
			durable.filters(), durable.Metadata[consumerGenerationKey], bound.Config.DeliverSubject, bound.Created)
	}
	var taken uint64
	var subjects []string
	for _, d := range deliveries {
		for _, m := range d.Messages {
			subjects = append(subjects, m.Subject)
			if defaultBranchSkewTakes(durable.filters(), m.Subject) {
				taken++
			}
		}
	}
	if after.Delivered.Consumer != taken {
		t.Errorf("the delivery durable delivered %d messages, want the %d that its filters %v take of the stored %q",
			after.Delivered.Consumer, taken, durable.filters(), subjects)
	}
}

func defaultBranchSkewEffects(t *testing.T, pool *store.Pool, delivery string) []string {
	t.Helper()
	var effects []string
	if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(effect order by effect), '{}') from applied_deliveries where delivery_id = $1`,
		delivery).Scan(&effects); err != nil {
		t.Fatalf("setup: read the effects applied for delivery %s: %v", delivery, err)
	}
	return effects
}

func defaultBranchSkewWindowRows(t *testing.T, pool *store.Pool) (positions, gaps int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select (select count(*) from merge_window_event_positions), (select count(*) from merge_window_event_gaps)`).
		Scan(&positions, &gaps); err != nil {
		t.Fatalf("setup: read the merge window's positions and gaps: %v", err)
	}
	return positions, gaps
}

// defaultBranchSkewClears is the clears recorded of d by its id and its name, and of every
// repository, each as its kind and key.
func defaultBranchSkewClears(t *testing.T, pool *store.Pool, d defaultBranchSkewDelivery) []string {
	t.Helper()
	var clears []string
	if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(kind || ' ' || key order by kind, key), '{}') from repository_fact_clears
		where kind = 'every' or (kind = 'id' and key = $1) or (kind = 'name' and key = $2)`,
		strconv.FormatInt(d.RepositoryID, 10), strings.ToLower(d.Repository)).Scan(&clears); err != nil {
		t.Fatalf("setup: read the clears recorded of %s: %v", d.Repository, err)
	}
	return clears
}
