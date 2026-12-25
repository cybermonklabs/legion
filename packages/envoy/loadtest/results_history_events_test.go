package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func historyDecoded(t *testing.T, d historyDelivery) (contracts.Envelope, githubbody.Body) {
	t.Helper()
	body := historyBody(t, d)
	projection, err := githubbody.Project(d.event, d.body)
	if err != nil {
		t.Fatalf("githubbody.Project of the %s body: %v", d.event, err)
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: d.event, Delivery: d.guid, Body: body, BodyProjection: projection}, "@legion")
	if len(envelopes) == 0 {
		t.Fatalf("the listener publishes no envelope of the %s body %s", d.event, d.body)
	}
	envelope := envelopes[len(envelopes)-1]
	var decoded githubbody.Body
	if projection != "" {
		if decoded, err = githubbody.Of(envelope); err != nil {
			t.Fatalf("githubbody.Of the %s envelope on %s: %v", d.event, envelope.Topic, err)
		}
	}
	return envelope, decoded
}

func historyPayload(t *testing.T, envelope contracts.Envelope) map[string]string {
	t.Helper()
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("the envelope's payload %s does not decode: %v", envelope.Payload, err)
	}
	return payload
}

func checkHistoryEventDecodes(t *testing.T, idx *historyIndex, e historyEvent, d historyDelivery) {
	t.Helper()
	envelope, decoded := historyDecoded(t, d)
	payload := historyPayload(t, envelope)
	if payload["repo"] != e.Repo {
		t.Errorf("the %s envelope names the repository %q; want %s", e.Kind, payload["repo"], e.Repo)
	}
	switch e.Kind {
	case "pull_request":
		pull, err := idx.pull(e.Repo, e.Number)
		if err != nil {
			t.Fatal(err)
		}
		event, err := githubbody.PullRequestOf(decoded)
		if err != nil {
			t.Fatalf("PullRequestOf: %v", err)
		}
		pr := event.PullRequest
		head := pull.Commits[len(pull.Commits)-1]
		if pr.Number != int64(e.Number) || pr.Head.SHA != head || pr.Head.Ref != pull.HeadRef || pr.Base.Ref != pull.BaseRef || pr.Title != pull.Title ||
			pr.Merged != e.Merged || pr.User.Login != pull.Author || event.Action != e.Action || payload["head_sha"] != head {
			t.Errorf("the %s pull_request of %s#%d decodes as %+v (payload %v); want the history's pull %+v", e.Action, e.Repo, e.Number, event, payload, pull)
		}
		if e.Merged && (pr.MergeCommitSHA == nil || *pr.MergeCommitSHA != e.MergeCommit || pr.MergedAt == nil || payload["merge_commit_sha"] != e.MergeCommit) {
			t.Errorf("the merge of %s#%d decodes with the merge commit %v at %v; want %s", e.Repo, e.Number, pr.MergeCommitSHA, pr.MergedAt, e.MergeCommit)
		}
	case "push":
		event, err := githubbody.PushOf(decoded)
		if err != nil {
			t.Fatalf("PushOf: %v", err)
		}
		if event.Ref != e.Ref || event.Before != e.Before || event.After != e.After || event.Forced != e.Forced ||
			event.Repository.DefaultBranch != idx.defaults[e.Repo] || len(event.Commits) != len(e.Commits) || payload["after"] != e.After {
			t.Errorf("the push %+v decodes as %+v; want its ref, heads, forced and the default branch %s", e, event, idx.defaults[e.Repo])
		}
		for i, raw := range event.Commits {
			var commit struct{ ID, Message string }
			if err := json.Unmarshal(raw, &commit); err != nil {
				t.Fatal(err)
			}
			want, err := idx.commit(e.Repo, e.Commits[i])
			if err != nil {
				t.Fatal(err)
			}
			if commit.ID != want.SHA || commit.Message != want.Message {
				t.Errorf("the push's commit %d is %+v; want the history's %s %q", i, commit, want.SHA, want.Message)
			}
		}
	case "merge_group":
		if payload["kind"] != "merge_group" || payload["head_sha"] != e.HeadSHA || payload["base_sha"] != e.BaseSHA || payload["base_ref"] != "refs/heads/"+e.Ref {
			t.Errorf("the merge group of %s#%d has the payload %v; want head %s on base %s at %s", e.Repo, e.Number, payload, e.HeadSHA, e.Ref, e.BaseSHA)
		}
	}
}

// Each event the plan feeds, before and in the window, is a body the listener publishes and
// Dispatch's decoders read (contracts.GithubEnvelopes, githubbody): a pull request whole at the
// history's head, refs, title, author, state and merge commit; a push with its ref, heads, forced
// flag, the repository's default branch, and each commit's id and message as the history holds
// them; a merge group at the merge commit.
func TestTheHistoryEventsDecodeWithDispatchsDecodersAtTheHistorysShas(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(300), 1, 60, 100)
	idx := newHistoryIndex(plan.History)
	sent := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	kinds := map[string]int{}
	for n, e := range plan.Prewindow.Events {
		d, err := historyEventDelivery(idx, e, "prewindow", n, sent)
		if err != nil {
			t.Fatalf("event %d: %v", n, err)
		}
		checkHistoryEventDecodes(t, idx, e, d)
		kinds[e.Kind+" "+e.Action]++
	}
	for n, s := range plan.Window {
		for i, e := range s.Events {
			d, err := historyEventDelivery(idx, e, "window", n*100+i, sent)
			if err != nil {
				t.Fatalf("step %d event %d: %v", n, i, err)
			}
			checkHistoryEventDecodes(t, idx, e, d)
			kinds[e.Kind+" "+e.Action]++
		}
	}
	for _, kind := range []string{"pull_request opened", "pull_request closed", "push ", "merge_group checks_requested"} {
		if kinds[kind] == 0 {
			t.Errorf("the plan feeds no %s event; want each kind decoded", kind)
		}
	}
}

// A whole head's CI deliveries are the CI the fake answers for it: one completed check run per run,
// which the CI lane takes for the head's pull request at its sha with the run's id and suite; the
// suite with its count of runs; and its workflow run of attempt 1, whose id is the suite's. The
// listener's own GitHub route takes each of them and each event, signed, and answers 200.
func TestTheHistoryCIDeliveriesAreTheFakesCIOfEachHead(t *testing.T) {
	t.Parallel()
	plan := mustPlanHistory(t, historyFixtureHeads(120), 1, 40, 60)
	idx := newHistoryIndex(plan.History)
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	const secret = "the copy's webhook secret"
	srv, spy := listenerRoute(t, secret)
	poster := webhookPoster{client: srv.Client(), listener: srv.URL, secret: secret}
	made := time.Date(2026, 12, 1, 11, 59, 0, 0, time.UTC)
	checked := 0
	for _, head := range plan.Prewindow.CIHeads {
		ci := githubfake.HeadCIOf(sample, head.Repo, head.SHA, made)
		pull, err := idx.pull(head.Repo, head.Number)
		if err != nil {
			t.Fatal(err)
		}
		deliveries, err := historyCIDeliveries(ci, pull, idx.defaults[head.Repo])
		if err != nil {
			t.Fatal(err)
		}
		if len(ci.Runs) == 0 {
			if len(deliveries) != 0 {
				t.Errorf("%s at %s draws no run and gets %d deliveries", head.Repo, head.SHA, len(deliveries))
			}
			continue
		}
		if len(deliveries) != len(ci.Runs)+2 {
			t.Fatalf("%s at %s gets %d deliveries for %d runs; want one per run, its suite and its workflow run", head.Repo, head.SHA, len(deliveries), len(ci.Runs))
		}
		number := strconv.Itoa(head.Number)
		for i, d := range deliveries {
			body := historyBody(t, d)
			if i < len(ci.Runs) {
				run := ci.Runs[i]
				obs := contracts.GithubCIObservations(d.event, body, "")
				if d.event != "check_run" || len(obs) != 1 || obs[0].SHA != head.SHA || obs[0].Number != number || obs[0].CheckRunID != uint64(run.ID) ||
					obs[0].SuiteID != strconv.FormatInt(ci.Suite, 10) || obs[0].Conclusion != "success" || obs[0].CheckName != run.Name {
					t.Errorf("the run %s of %s#%d is the observation %+v; want run %d of suite %d at %s", run.Name, head.Repo, head.Number, obs, run.ID, ci.Suite, head.SHA)
				}
				continue
			}
			switch d.event {
			case "check_suite":
				obs := contracts.GithubCIObservations(d.event, body, "")
				if len(obs) != 1 || obs[0].SuiteID != strconv.FormatInt(ci.Suite, 10) || obs[0].SuiteLatestRuns != len(ci.Runs) || obs[0].Number != number {
					t.Errorf("the suite of %s#%d is the observation %+v; want suite %d of %d runs", head.Repo, head.Number, obs, ci.Suite, len(ci.Runs))
				}
			case "workflow_run":
				obs := contracts.GithubSuiteEventObservations(d.event, body)
				if len(obs) != 1 || obs[0].SuiteID != strconv.FormatInt(ci.Suite, 10) || obs[0].RunID != obs[0].SuiteID || obs[0].Attempt != 1 ||
					obs[0].Number != number || obs[0].Path != ci.WorkflowPath {
					t.Errorf("the workflow run of %s#%d is the observation %+v; want attempt 1 of run %d", head.Repo, head.Number, obs, ci.Suite)
				}
			default:
				t.Errorf("delivery %d of %s#%d is a %s; want the suite, then the workflow run", i, head.Repo, head.Number, d.event)
			}
		}
		for _, d := range deliveries {
			if answer, _ := poster.postBody(context.Background(), d.event, d.guid, d.body); answer != strconv.Itoa(http.StatusOK) {
				t.Errorf("the listener answered the %s of %s#%d %s; want 200", d.event, head.Repo, head.Number, answer)
			}
		}
		checked++
	}
	for n, e := range plan.Prewindow.Events {
		d, err := historyEventDelivery(idx, e, "prewindow", n, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if answer, _ := poster.postBody(context.Background(), d.event, d.guid, d.body); answer != strconv.Itoa(http.StatusOK) {
			t.Errorf("the listener answered the %s %s of %s %s; want 200", e.Kind, e.Action, e.Repo, answer)
		}
	}
	published, recorded, _ := spy.take()
	if checked == 0 || recorded == 0 || len(published) == 0 || !slices.ContainsFunc(published, func(topic string) bool { return topic != "" }) {
		t.Errorf("checked %d heads' CI; the listener recorded %d CI observations and published %d envelopes; want each", checked, recorded, len(published))
	}
}

func historyBody(t *testing.T, d historyDelivery) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(d.body, &body); err != nil {
		t.Fatalf("the %s body does not decode: %v", d.event, err)
	}
	return body
}
