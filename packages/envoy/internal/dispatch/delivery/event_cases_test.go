package delivery

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type eventCase struct {
	name     string
	envelope func(t *testing.T, guid string, number int) *contracts.Envelope
	seed     func(t *testing.T, pool *store.Pool, number int)
	write    *regexp.Regexp
	part     eventPart
	group    bool
}

var (
	writesHead        = regexp.MustCompile(`insert into pull_request_heads`)
	writesLostClose   = regexp.MustCompile(`update pull_request_heads set checked_at = null`)
	writesWindowFacts = regexp.MustCompile(`insert into pull_request_window_facts`)
)

func eventCases() []eventCase {
	at := formerHeadsAt
	pull := func(name, before string, body func(issue string, number int) map[string]any) eventCase {
		seed := seedEventIssue
		if before != "" {
			seed = seedEventPullRequest(before)
		}
		return eventCase{name: name, seed: seed, write: writesHead, part: partPullRequest, envelope: func(t *testing.T, guid string, number int) *contracts.Envelope {
			t.Helper()
			payload := withTestIDs(envelopePayload(t, body(fmt.Sprintf("HEAD-%d", number), number)), deliveryRepo, number)
			payload["head_ref"] = eventBranch(number)
			envelope := mergeGroupEnvelope(t, guid, payload)
			envelope.Topic = contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(number))
			return envelope
		}}
	}
	event := func(of func(number int) prEvent) func(string, int) map[string]any {
		return func(issue string, number int) map[string]any {
			return (&formerHeadsRig{issue: issue}).webhook(deliveryRepo, number, of(number))
		}
	}
	return []eventCase{
		pull("pull request opened", "", event(func(number int) prEvent { return opened(eventHead(number), at(10)) })),
		pull("pull request synchronized", "open", event(func(number int) prEvent {
			return pushed(eventHead(number), "b"+eventHead(number)[1:], at(10))
		})),
		pull("pull request edited", "open", event(func(number int) prEvent {
			return prEvent{action: "edited", state: "open", head: eventHead(number), at: at(10)}
		})),
		pull("pull request closed unmerged", "open", event(func(number int) prEvent { return closedUnmerged(eventHead(number), at(10)) })),
		pull("pull request merged", "open", func(issue string, number int) map[string]any {
			merged := at(10).Format(time.RFC3339)
			return pullRequestWebhook(issue, "closed", number, eventHead(number), "main", "c"+eventHead(number)[1:], merged, merged)
		}),
		pull("pull request reopened", "closed", event(func(number int) prEvent { return reopened(eventHead(number), at(10)) })),
		{
			name: "push that deletes a branch", seed: seedEventPullRequest("open"), write: writesLostClose, part: partPush,
			envelope: func(t *testing.T, guid string, number int) *contracts.Envelope {
				t.Helper()
				envelope := windowTestPushEnvelope(t, eventBranch(number), eventHead(number), strings.Repeat("0", 40), "")
				envelope.SourceEventID, envelope.DedupeKey = guid, "github."+guid
				return &envelope
			},
		},
		{
			name: "settlement of an open pull request", seed: seedCreditedPullRequest, write: writesOwedMark, part: partChecks,
			envelope: func(t *testing.T, guid string, number int) *contracts.Envelope {
				t.Helper()
				envelope := mergeGroupEnvelope(t, guid, map[string]string{"repo": deliveryRepo})
				envelope.Topic = contracts.GithubSubject("acme", "widgets", fmt.Sprintf("pr.%d.checks", number))
				envelope.Payload = settlementPayload(deliveryRepo, number, eventHead(number))
				return envelope
			},
		},
		{
			name: "merge group", group: true, seed: seedNothing,
			envelope: func(t *testing.T, guid string, number int) *contracts.Envelope {
				t.Helper()
				return mergeGroupEnvelope(t, guid, mergeGroupFields(deliveryRepo, "checks_requested", eventHead(number)))
			},
		},
		{
			name: "workflow run of a merge group", group: true, seed: seedNothing,
			envelope: func(t *testing.T, guid string, number int) *contracts.Envelope {
				t.Helper()
				fields := cancelRunFields(deliveryRepo, ".github/workflows/ci.yaml",
					"gh-readonly-queue/main/pr-7-"+eventHead(number), "merge_group", "requested", number, at(10))
				fields["head_sha"] = eventHead(number)
				return workflowEnvelope(t, guid, fields)
			},
		},
	}
}

func eventHead(number int) string { return fmt.Sprintf("%040d", number) }

func eventBranch(number int) string { return fmt.Sprintf("topic-%d", number) }

func seedNothing(*testing.T, *store.Pool, int) {}

func seedEventIssue(t *testing.T, pool *store.Pool, number int) {
	t.Helper()
	seedHeadIssue(t, t.Context(), pool, number)
}

func seedEventPullRequest(state string) func(*testing.T, *store.Pool, int) {
	return func(t *testing.T, pool *store.Pool, number int) {
		t.Helper()
		ctx, at := t.Context(), formerHeadsAt(0)
		issue := seedHeadIssue(t, ctx, pool, number)
		head := PullRequestHead{
			Repo: deliveryRepo, Number: number, HeadSHA: eventHead(number), HeadRef: eventBranch(number), BaseRef: "main", State: state,
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number), EventAt: &at, CheckedAt: &at,
		}
		if state == "merged" {
			head.IssueKey, head.AttributionSource = &issue, string(sourceTitleBody)
			head.MergeCommitSHA, head.MergedAt = "c"+eventHead(number)[1:], &at
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(withTestHeadIDs(head))); err != nil {
			t.Fatalf("store the %s #%d: %v", state, number, err)
		}
		if state == "open" {
			recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(number),
				"head_sha": eventHead(number), "head_ref": eventBranch(number), "base_ref": "main", "draft": "false", "stack_read": "true"})
		}
		clearMarksOf(t, pool, issue)
	}
}

func seedCreditedPullRequest(t *testing.T, pool *store.Pool, number int) {
	t.Helper()
	seedEventPullRequest("open")(t, pool, number)
	issue := fmt.Sprintf("HEAD-%d", number)
	if _, err := pool.Exec(t.Context(), `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`,
		deliveryRepo, number, issue, sourceTitleBody); err != nil {
		t.Fatalf("credit #%d to %s: %v", number, issue, err)
	}
	clearMarksOf(t, pool, issue)
}

func clearMarksOf(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	for marks := range marksOfAnIssue {
		if _, err := pool.Exec(t.Context(), `delete from `+marks+` where issue_key = $1`, issue); err != nil {
			t.Fatalf("clear the marks that the seed of %s left: %v", issue, err)
		}
	}
}

var eventTables = []struct{ name, key string }{
	{"branch_commits", "sha"},
	{"check_state_pull_scope_owed", "issue_key"},
	{"check_states_owed", "issue_key"},
	{"events", "issue_key"},
	{"issue_last_event", "key"},
	{"issue_list_times", "key"},
	{"issues", "key"},
	{"merge_group_cancel_events", "head_sha"},
	{"merge_group_cancel_runs", "run_id"},
	{"merge_window_base_force_pushes", "base_ref"},
	{"merge_window_dispatch_changes", "number"},
	{"merge_window_events", "number"},
	{"merge_window_merge_groups", "head_sha"},
	{"merge_window_repairs", "number"},
	{"pull_request_former_heads", "number"},
	{"pull_request_heads", "number"},
	{"pull_request_window_checks", "number"},
	{"pull_request_window_facts", "number"},
	{"pushed_branches_test", "branch"},
}

var (
	ownOfEachRun = map[string]bool{
		"check_state_pull_scope_owed.generation":       true,
		"check_states_owed.id":                         true,
		"events.id":                                    true,
		"issue_last_event.last_event_id":               true,
		"merge_group_cancel_events.id":                 true,
		"merge_window_dispatch_changes.id":             true,
		"merge_window_dispatch_changes.source_id":      true,
		"merge_window_events.id":                       true,
		"pull_request_heads.read_inputs_digest":        true,
		"pull_request_heads.signed_launch_facts_order": true,
		"pull_request_heads.unread_marks":              true,
		"pull_request_window_checks.version":           true,
		"pull_request_window_facts.queue_request":      true,
	}
	marksOfAnIssue = map[string]bool{"check_state_pull_scope_owed": true, "check_states_owed": true}
)

func databaseFacts(t *testing.T, pool *store.Pool, number int) map[string][]string {
	t.Helper()
	digits := strconv.Itoa(number)
	facts := map[string][]string{}
	for _, table := range eventTables {
		rows, err := pool.Query(t.Context(), fmt.Sprintf(`select * from %s where %s::text like '%%' || $1 || '%%'`, table.name, table.key), digits)
		if err != nil {
			t.Fatalf("read %s of #%d: %v", table.name, number, err)
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			columns := row.FieldDescriptions()
			targets := make([]any, len(columns))
			for i, column := range columns {
				switch column.DataTypeOID {
				case pgtype.JSONOID, pgtype.JSONBOID:
					targets[i] = new([]byte)
				default:
					targets[i] = new(any)
				}
			}
			if err := row.Scan(targets...); err != nil {
				return "", err
			}
			var shown []string
			for i, column := range columns {
				var value any
				switch target := targets[i].(type) {
				case *[]byte:
					if *target != nil {
						value = string(*target)
					}
				case *any:
					value = *target
				}
				if value != nil && value != "" && (column.DataTypeOID == pgtype.TimestamptzOID || ownOfEachRun[table.name+"."+column.Name]) {
					value = "set"
				}
				shown = append(shown, fmt.Sprintf("%s=%v", column.Name, value))
			}
			return strings.ReplaceAll(strings.Join(shown, " "), digits, "N"), nil
		})
		if err != nil {
			t.Fatalf("read %s of #%d: %v", table.name, number, err)
		}
		if len(stored) != 0 {
			slices.Sort(stored)
			if marksOfAnIssue[table.name] {
				stored = slices.Compact(stored)
			}
			facts[table.name] = stored
		}
	}
	return facts
}

func factsApart(got, want map[string][]string) string {
	var apart []string
	for _, table := range eventTables {
		if !slices.Equal(got[table.name], want[table.name]) {
			apart = append(apart, fmt.Sprintf("%s holds\n\t%s\nwant\n\t%s", table.name,
				strings.Join(got[table.name], "\n\t"), strings.Join(want[table.name], "\n\t")))
		}
	}
	return strings.Join(apart, "\n")
}

type branchPushes struct{}

func (branchPushes) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (func(), error) {
	_, err := tx.Exec(ctx, `insert into pushed_branches_test (repo, branch) values ($1, $2) on conflict do nothing`, repo, branch)
	return nil, err
}

func (branchPushes) MarkGranted(context.Context, pgx.Tx, int64, string, []string) error {
	return nil
}
