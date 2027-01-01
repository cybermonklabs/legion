package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFailedPartIsHandedBackKeptOrGivenUp(t *testing.T) {
	t.Parallel()
	refusal := func(code string) error { return &pgconn.PgError{Code: code, Message: "refused"} }
	for _, row := range []struct {
		name          string
		part          eventPart
		err           error
		before, atEnd fate
	}{
		{"a payload that cannot be read", partEnvelope, errMalformedPayload, giveUp, giveUp},
		{"a merge group event with no dedupe key", partMergeGroup, errMalformedPayload, giveUp, giveUp},
		{"an authority event that names no delivery", partAuthority, errMalformedPayload, giveUp, giveUp},
		{"a settlement whose CI record is gone", partChecks, errMergedHeadCILost, giveUp, giveUp},
		{"a merge whose CI record is lost", partPullRequest, errMergedHeadCILost, giveUp, giveUp},
		{"a value that PostgreSQL cannot store", partPush, refusal(pgerrcode.CharacterNotInRepertoire), giveUp, giveUp},
		{"a value of a head row that PostgreSQL cannot store", partPullRequest, refusal(pgerrcode.UntranslatableCharacter), giveUp, giveUp},
		{"a repository without the App", partPullRequest, githubapp.ErrNoInstallation, giveUp, giveUp},

		{"an authority event that was not stored", partAuthority, context.DeadlineExceeded, handBack, handBack},
		{"an authority event that met a rate limit", partAuthority, &githubapp.RateLimitError{Status: 429}, handBack, handBack},

		{"a rate limit", partPullRequest, &githubapp.RateLimitError{Status: 403}, keep, keep},
		{"a repository that the App cannot read", partPullRequest, githubapp.ErrRepositoryUnreadable, keep, keep},
		{"a pull request that GitHub does not show", partPullRequest, ErrPullRequestNotFound, keep, keep},
		{"a run that GitHub does not show", partDeployRun, ErrRunNotFound, keep, keep},
		{"a run that GitHub refuses to show", partDeployRun, ErrRunRefused, keep, keep},
		{"a deploy repository without the App", partDeployRun, fmt.Errorf("%w: %w", errDeployNotInstalled, githubapp.ErrNoInstallation), keep, keep},
		{"a merge that carries no label", partPullRequest, errUnclassifiedPullRequest, keep, keep},
		{"an event that names too little for the merge window", partMergeWindow, errWindowMalformed, keep, keep},

		{"a head row that was not stored", partPullRequest, context.DeadlineExceeded, handBack, keep},
		{"a row that another writer's row refuses", partChecks, refusal(pgerrcode.UniqueViolation), handBack, keep},
		{"a push that no importer took", partPush, errors.New("refused"), handBack, keep},
		{"a window write that did not commit", partMergeWindow, errWindowNotRecorded, handBack, keep},
		{"a settlement whose older completion times were not read", partMergeWindow, fmt.Errorf("%w: %w", errWindowNotRecorded, errWindowLegacyUnread), handBack, handBack},
		{"a merge group event that was not recorded", partMergeGroup, context.DeadlineExceeded, handBack, giveUp},
		{"a merge group event that another writer's row refuses", partMergeGroup, refusal(pgerrcode.UniqueViolation), handBack, giveUp},
		{"a default-branch run whose owed read was not recorded", partDefaultBranch, context.DeadlineExceeded, handBack, giveUp},
		{"a default-branch run whose payload cannot be read", partDefaultBranch, errMalformedPayload, giveUp, giveUp},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			wrapped := fmt.Errorf("the event: %w", fmt.Errorf("the call: %w", row.err))
			for _, given := range []struct {
				name  string
				err   error
				spent bool
				want  fate
			}{
				{"before the limit", row.err, false, row.before},
				{"at the limit", row.err, true, row.atEnd},
				{"wrapped twice, before the limit", wrapped, false, row.before},
				{"wrapped twice, at the limit", wrapped, true, row.atEnd},
			} {
				if got := fateOf(partFailure{row.part, given.err}, given.spent); got != given.want {
					t.Errorf("%s: %s, want %s", given.name, got, given.want)
				}
			}
		})
	}
}

func joined(failures []partFailure) error {
	var errs []error
	for _, f := range failures {
		errs = append(errs, f.err)
	}
	return errors.Join(errs...)
}

func (in *Intake) handlePullRequestEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	wrote, failures := in.eventApply().pullRequest(ctx, settings, payload)
	return wrote, errors.Join(failures...)
}

var (
	writesOwedMark      = regexp.MustCompile(`check_states_owe_ci_pull_request`)
	writesPushedBranch  = regexp.MustCompile(`insert into pushed_branches_test`)
	writesMergeGroup    = regexp.MustCompile(`insert into merge_group_cancel_events`)
	writesMergeGroupRun = regexp.MustCompile(`insert into merge_group_cancel_runs`)
	writesOwedEnvelope  = regexp.MustCompile(`insert into delivery_owed_envelopes`)
	writesWindowRepair  = regexp.MustCompile(`insert into merge_window_repairs`)
)

func eventCaseNamed(t *testing.T, name string) eventCase {
	t.Helper()
	cases := eventCases()
	i := slices.IndexFunc(cases, func(event eventCase) bool { return event.name == name })
	if i < 0 {
		t.Fatalf("no event case is named %q", name)
	}
	return cases[i]
}

func changedPayload(t *testing.T, envelope *contracts.Envelope, change func(map[string]any)) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	change(payload)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Payload = string(raw)
}

func TestEachFailureOfAnEventIsReturned(t *testing.T) {
	t.Parallel()
	database, ctx := deliveryTestPool(t)
	createEventTables(t, database)
	settings := seedDeliverySettings(t, ctx, database)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	})
	failing := &failingCalls{}
	pool := storetest.Traced(t, database, failing, nil)
	in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	in.windowRepos, in.cancels, in.pushes = []string{deliveryRepo}, cancelTestEntries, branchPushes{pool}
	in.mergedHeadRecords = noHeadRecord{}

	workflowRun := func(path string) func(*testing.T, *contracts.Envelope) {
		return func(t *testing.T, envelope *contracts.Envelope) {
			t.Helper()
			changedPayload(t, envelope, func(payload map[string]any) { payload["path"], payload["head_branch"] = path, "main" })
		}
	}
	const (
		opened, push, settlement  = "pull request opened", "push that deletes a branch", "settlement of a merged pull request"
		mergeGroup, mergeGroupRun = "merge group", "workflow run of a merge group"
	)
	for i, row := range []struct {
		name, event string
		change      func(*testing.T, *contracts.Envelope)
		fails       *regexp.Regexp
		want        []string
	}{
		{"a push whose lost closes were not marked", push, nil, writesLostClose, []string{"push: hand back"}},
		{"a push that no importer took", push, nil, writesPushedBranch, []string{"push: hand back"}},
		{"a push that failed in both", push, nil, eitherOf(writesLostClose, writesPushedBranch), []string{"push: hand back", "push: hand back"}},
		{"a settlement that marked no issue", settlement, nil, writesOwedMark, []string{"checks: hand back", "checks: give up"}},
		{"a settlement whose CI record is gone", settlement, nil, nil, []string{"checks: give up"}},
		{"a merge group event", mergeGroup, nil, writesMergeGroup, []string{"merge_group: hand back"}},
		{"a merge group event with no dedupe key", mergeGroup, func(_ *testing.T, envelope *contracts.Envelope) { envelope.DedupeKey = "" }, nil, []string{"merge_group: give up"}},
		{"a workflow run of a merge group", mergeGroupRun, nil, writesMergeGroupRun, []string{"merge_group: hand back"}},
		{"a workflow run of a merge group that names no attempt", mergeGroupRun, func(t *testing.T, envelope *contracts.Envelope) {
			changedPayload(t, envelope, func(payload map[string]any) { delete(payload, "run_attempt") })
		}, nil, []string{"merge_group: give up"}},
		{"a deploy run that GitHub refuses to show", mergeGroupRun, workflowRun(settings.DeployWorkflowPath), nil, []string{"deploy_run: keep"}},
		{"a run of the pull request checks that GitHub refuses to show", mergeGroupRun, workflowRun(settings.PRChecksWorkflowPath), nil, []string{"deploy_run: keep"}},
		{"a pull request whose repository cannot be read", opened, func(t *testing.T, envelope *contracts.Envelope) {
			changedPayload(t, envelope, func(payload map[string]any) { payload["repo"] = "widgets" })
		}, nil, []string{"pull_request: give up"}},
		{"a pull request opened, whose head and window facts were not stored", opened, nil, eitherOf(writesHead, writesWindowFacts),
			[]string{"pull_request: hand back", "merge_window: hand back"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			event, number := eventCaseNamed(t, row.event), firstEventNumber+i
			event.seed(t, database, number)
			envelope := event.envelope(t, eventGUID(number), number)
			if row.change != nil {
				row.change(t, envelope)
			}
			if row.fails != nil {
				failing.failMatching(eventGUID(number), row.fails)
			}
			_, failures := in.route(ctx, &settings, envelope)
			var got []string
			for _, f := range failures {
				got = append(got, fmt.Sprintf("%s: %s", f.part, fateOf(f, false)))
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("route returned %q, want %q: %v; the calls that failed: %q", got, row.want, joined(failures), failing.refused(eventGUID(number)))
			}
		})
	}
}

func TestAnUnreadablePayloadIsGivenUpAtItsFirstDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		data func(t *testing.T, envelope *contracts.Envelope) []byte
		guid string
	}{
		{"a payload that is no object", func(t *testing.T, envelope *contracts.Envelope) []byte {
			t.Helper()
			envelope.Payload = `["pr","opened"]`
			raw, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}, eventGUID(firstEventNumber)},
		{"an envelope that is no JSON", func(*testing.T, *contracts.Envelope) []byte { return []byte("not JSON") }, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := startEventRig(t)
			answers := durableAnswers(t, rig.client)
			envelope := eventCaseNamed(t, "pull request opened").envelope(t, eventGUID(firstEventNumber), firstEventNumber)
			if _, err := rig.client.JS().Publish(envelope.Topic, row.data(t, envelope), natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("publish the event: %v", err)
			}
			awaitAcknowledged(t, rig.client)
			rig.requireGivenUp(t, partEnvelope, row.guid, envelope.Topic)
			if got := answersOnceAcknowledged(t, answers, 1); !slices.Equal(got, []string{"+ACK"}) {
				t.Errorf("the event was answered %q, want one acknowledgement", got)
			}
			if gaps := count(t, t.Context(), rig.pool, `select count(*) from merge_window_event_gaps where repo = 'acme/widgets'`); gaps != 1 {
				t.Errorf("the merge window holds %d gaps of the repository, want one", gaps)
			}
		})
	}
}

func TestAMergeGroupEventIsGivenUpAtTheLimit(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]*regexp.Regexp{"merge group": writesMergeGroup, "workflow run of a merge group": writesMergeGroupRun} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := startEventRig(t)
			answers := durableAnswers(t, rig.client)
			event, guid := eventCaseNamed(t, name), eventGUID(firstEventNumber)
			rig.failing.failMatching(guid, write)
			rig.deliver(t, event, firstEventNumber)
			awaitAcknowledged(t, rig.client)
			rig.requireGivenUp(t, partMergeGroup, guid, event.envelope(t, guid, firstEventNumber).Topic)
			var acknowledged, handedBack int
			for _, answer := range answersOnceAcknowledged(t, answers, 1) {
				switch {
				case answer == "+ACK":
					acknowledged++
				case strings.HasPrefix(answer, "-NAK"):
					handedBack++
				}
			}
			if acknowledged != 1 || handedBack != eventDeliveryLimit-1 {
				t.Errorf("the event was acknowledged %d times and handed back %d times, want once after %d hand-backs", acknowledged, handedBack, eventDeliveryLimit-1)
			}
			if kept := rig.kept(t, firstEventNumber); len(kept) != 0 {
				t.Errorf("the event is kept with %q, want nothing kept: the group is over", kept)
			}
		})
	}
}

func (r *eventRig) requireGivenUp(t *testing.T, part eventPart, guid, subject string) {
	t.Helper()
	want := map[string]int64{fmt.Sprintf("%s %s", part, outcomeGaveUp): 1}
	if got := r.unapplied(); !maps.Equal(got, want) {
		t.Errorf("the counts of what was not applied are %v, want %v", got, want)
	}
	lines := messagesOf(r.logs(), eventGivenUpLine)
	if len(lines) != 1 {
		t.Fatalf("the lines of what was given up are %v, want one", lines)
	}
	if line := lines[0]; line["level"] != "ERROR" || line["part"] != string(part) || line["delivery_guid"] != guid || line["subject"] != subject || line["error"] == nil {
		t.Errorf("the line of what was given up is %v, want an ERROR of part %s that names delivery %q, subject %s and the error", line, part, guid, subject)
	}
}

func (r *eventRig) unapplied() map[string]int64 { return r.outcomes.counts() }

func (o *EventOutcomes) counts() map[string]int64 {
	counts := map[string]int64{}
	for _, sample := range o.unapplied.Samples() {
		if sample.Value != 0 {
			counts[sample.Labels[0][1]+" "+sample.Labels[1][1]] = sample.Value
		}
	}
	return counts
}
