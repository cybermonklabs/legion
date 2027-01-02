package main

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const webhooksFile = "webhooks.json"

const webhookSender = "loadgen-webhooks"

const webhookBase = "main"

const webhookInflight = 256

const (
	webhooksEndedByPlan = "planned_end"
	webhooksEndedByStop = "stop"
)

// The listener takes a commit status from this App's webhook alone (webhook.WithStatusApp), and
// answers 200 to one from any other without recording it.
const webhookStatusApp = "5341305"

type webhookDraw struct {
	event, action string
	head          prHead
	base          bool
	at            time.Time
	run           int64
	seq           int64
}

func (d webhookDraw) id(n int64) int64 {
	return (d.run%1_000_000)*1_000_000_000 + d.seq*8 + n
}

func (d webhookDraw) sha(what string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("loadgen-webhooks:%d:%d:%s", d.run, d.seq, what))))
}

func (d webhookDraw) guid() string {
	sum := sha1.Sum([]byte(fmt.Sprintf("loadgen-webhooks-delivery:%d:%d", d.run, d.seq)))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func (d webhookDraw) repository() map[string]any {
	owner, name, _ := strings.Cut(d.head.Repo, "/")
	id, _, _ := d.head.identity()
	return map[string]any{
		"id": id, "full_name": d.head.Repo, "name": name, "private": false,
		"owner": map[string]any{"login": owner, "type": "Organization"}, "default_branch": webhookBase,
	}
}

func (d webhookDraw) when() string { return d.at.UTC().Format(time.RFC3339) }

func (d webhookDraw) branch() string { return "loadgen-" + strconv.Itoa(d.head.Number) }

func (d webhookDraw) user() map[string]any {
	return map[string]any{"login": webhookSender, "id": 1, "type": "User"}
}

func (d webhookDraw) pullRequests() []any {
	return []any{map[string]any{
		"number": d.head.Number,
		"head":   map[string]any{"sha": d.head.SHA, "ref": d.branch(), "repo": map[string]any{"full_name": d.head.Repo}},
		"base":   map[string]any{"ref": webhookBase, "repo": map[string]any{"full_name": d.head.Repo}},
	}}
}

func (d webhookDraw) madeUpIDs() bool {
	return d.head.PullRequestID == 0 && strings.HasPrefix(d.event, "pull_request")
}

func (d webhookDraw) pullRequest() map[string]any {
	repositoryID, id, title := d.head.identity()
	return map[string]any{
		"id": id, "number": d.head.Number, "title": title, "state": "open",
		"merged": false, "draft": false, "updated_at": d.when(), "user": d.user(),
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", d.head.Repo, d.head.Number),
		"head":     map[string]any{"sha": d.head.SHA, "ref": d.branch(), "repo": map[string]any{"full_name": d.head.Repo}},
		"base":     map[string]any{"ref": webhookBase, "sha": githubfake.BranchSHA(d.head.Repo, webhookBase), "repo": map[string]any{"id": repositoryID, "full_name": d.head.Repo}},
	}
}

func finished(action string) bool { return action == "completed" }

func ciStatus(action string) (status string, conclusion any) {
	switch action {
	case "completed":
		return "completed", "success"
	case "requested", "queued", "waiting":
		return "queued", nil
	}
	return "in_progress", nil
}

var webhookBodies = map[string]func(d webhookDraw) map[string]any{
	"check_run": func(d webhookDraw) map[string]any {
		status, conclusion := ciStatus(d.action)
		run := map[string]any{
			"id": d.id(0), "name": "loadgen check " + strconv.FormatInt(d.seq%20, 10), "head_sha": d.head.SHA,
			"status": status, "conclusion": conclusion, "started_at": d.when(),
			"app":           map[string]any{"id": 15368, "slug": "github-actions"},
			"details_url":   fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", d.head.Repo, d.id(2), d.id(0)),
			"check_suite":   map[string]any{"id": d.id(1), "head_branch": d.branch()},
			"pull_requests": d.pullRequests(),
		}
		if finished(d.action) {
			run["completed_at"] = d.when()
		}
		return map[string]any{"action": d.action, "check_run": run, "repository": d.repository(), "sender": d.user()}
	},
	"check_suite": func(d webhookDraw) map[string]any {
		status, conclusion := ciStatus(d.action)
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "check_suite": map[string]any{
			"id": d.id(1), "head_sha": d.head.SHA, "head_branch": d.branch(), "status": status, "conclusion": conclusion,
			"updated_at": d.when(), "app": map[string]any{"id": 15368, "slug": "github-actions"}, "pull_requests": d.pullRequests(),
		}}
	},
	"workflow_run": func(d webhookDraw) map[string]any {
		status, conclusion := ciStatus(d.action)
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(),
			"workflow": map[string]any{"id": 1, "name": "ci", "path": ".github/workflows/ci.yaml"},
			"workflow_run": map[string]any{
				"id": d.id(2), "name": "ci", "path": ".github/workflows/ci.yaml", "head_sha": d.head.SHA, "head_branch": d.branch(),
				"event": "pull_request", "status": status, "conclusion": conclusion, "run_attempt": 1,
				"run_started_at": d.when(), "updated_at": d.when(), "pull_requests": d.pullRequests(),
				"html_url":        fmt.Sprintf("https://github.com/%s/actions/runs/%d", d.head.Repo, d.id(2)),
				"head_repository": map[string]any{"full_name": d.head.Repo},
			}}
	},
	"workflow_job": func(d webhookDraw) map[string]any {
		status, conclusion := ciStatus(d.action)
		job := map[string]any{
			"id": d.id(3), "run_id": d.id(2), "run_attempt": 1, "name": "loadgen job", "workflow_name": "ci",
			"head_sha": d.head.SHA, "head_branch": d.branch(), "status": status, "conclusion": conclusion, "started_at": d.when(),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", d.head.Repo, d.id(2), d.id(3)),
		}
		if finished(d.action) {
			job["completed_at"] = d.when()
		}
		return map[string]any{"action": d.action, "workflow_job": job, "repository": d.repository(), "sender": d.user()}
	},
	"merge_group": func(d webhookDraw) map[string]any {
		head, base := d.sha("merge group head"), d.sha("merge group base")
		body := map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "merge_group": map[string]any{
			"head_sha": head, "head_ref": fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", d.head.Number, base),
			"base_sha": base, "base_ref": "refs/heads/main",
			"head_commit": map[string]any{"id": head, "tree_id": d.sha("merge group tree"), "message": "Merge pull request #" + strconv.Itoa(d.head.Number),
				"timestamp": d.when(), "author": map[string]any{"name": webhookSender}, "committer": map[string]any{"name": "GitHub"}},
		}}
		if d.action == "destroyed" {
			body["reason"] = "dequeued"
		}
		return body
	},
	"status": func(d webhookDraw) map[string]any {
		return map[string]any{"id": d.id(0), "sha": d.head.SHA, "name": d.head.Repo, "context": "loadgen status", "state": "success",
			"description": "loadgen status " + strconv.FormatInt(d.seq, 10), "target_url": fmt.Sprintf("https://github.com/%s/pull/%d", d.head.Repo, d.head.Number),
			"created_at": d.when(), "updated_at": d.when(), "repository": d.repository(), "sender": d.user(),
			"branches": []any{map[string]any{"name": d.branch(), "commit": map[string]any{"sha": d.head.SHA}}}}
	},
	"pull_request": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "number": d.head.Number, "pull_request": d.pullRequest(), "repository": d.repository(), "sender": d.user()}
	},
	"issue_comment": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(),
			"issue": map[string]any{"number": d.head.Number, "title": "loadgen pull request " + strconv.Itoa(d.head.Number), "state": "open",
				"pull_request": map[string]any{"url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", d.head.Repo, d.head.Number)}},
			"comment": map[string]any{"id": d.id(4), "body": "loadgen comment " + strconv.FormatInt(d.seq, 10), "user": d.user(),
				"created_at": d.when(), "updated_at": d.when(), "html_url": fmt.Sprintf("https://github.com/%s/pull/%d#issuecomment-%d", d.head.Repo, d.head.Number, d.id(4))}}
	},
	"pull_request_review": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "pull_request": d.pullRequest(),
			"review": map[string]any{"id": d.id(5), "state": "commented", "body": "loadgen review " + strconv.FormatInt(d.seq, 10),
				"commit_id": d.head.SHA, "submitted_at": d.when(), "user": d.user()}}
	},
	"pull_request_review_comment": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "pull_request": d.pullRequest(),
			"comment": map[string]any{"id": d.id(4), "pull_request_review_id": d.id(5), "body": "loadgen review comment " + strconv.FormatInt(d.seq, 10),
				"commit_id": d.head.SHA, "path": "README.md", "user": d.user(), "created_at": d.when(), "updated_at": d.when()}}
	},
	"push": func(d webhookDraw) map[string]any {
		after := d.sha("push")
		ref, before := "refs/heads/"+d.branch(), d.head.SHA
		if d.base {
			ref, before = "refs/heads/"+webhookBase, d.sha("base")
		}
		return map[string]any{"ref": ref, "before": before, "after": after, "created": false, "deleted": false,
			"forced": false, "repository": d.repository(), "sender": d.user(), "pusher": map[string]any{"name": webhookSender},
			"commits":     []any{map[string]any{"id": after, "message": "loadgen push", "timestamp": d.when()}},
			"head_commit": map[string]any{"id": after, "message": "loadgen push", "timestamp": d.when()}}
	},
	"issues": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "issue": map[string]any{
			"id": d.id(6), "number": d.head.Number, "title": "loadgen issue " + strconv.Itoa(d.head.Number), "state": "open",
			"updated_at": d.when(), "user": d.user()}}
	},
	"sub_issues": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(),
			"parent_issue_id": d.id(6), "sub_issue_id": d.id(7),
			"parent_issue": map[string]any{"id": d.id(6), "number": d.head.Number, "title": "loadgen issue", "state": "open"},
			"sub_issue":    map[string]any{"id": d.id(7), "number": d.head.Number, "title": "loadgen sub-issue", "state": "open"}}
	},
}

var webhookLeftOut = map[string]string{
	"repository":                "an authority event ends what Dispatch's GitHub snippet cache serves for the repository its numeric id names (contracts.DecodeGitHubAuthorityEvent); the day's rates name no repository, and one picked for them would end the cache of a repository the day ended nothing of",
	"installation":              "an authority event ends what Dispatch's GitHub snippet cache serves for each repository of the installation it names deleted or suspended (contracts.DecodeGitHubAuthorityEvent); one made up would end the copy's installations, which the day did not",
	"installation_repositories": "an authority event ends what Dispatch's GitHub snippet cache serves for each repository it names removed from the App (contracts.DecodeGitHubAuthorityEvent); one made up would end repositories of the copy the day kept",
	"github_app_authorization":  "an authority event ends what Dispatch serves a person whose GitHub user id it names revoked (contracts.DecodeGitHubAuthorityEvent); the copy holds none of production's user ids",
	"repository_ruleset":        "a ruleset event replaces what Dispatch's merge window keeps of the ruleset it names and holds against the branch rules GitHub answers (delivery.recordReadinessPolicy, windowReadinessPolicy.matches); the copy holds none of production's rulesets, and one made up would have the window hold a repository to a ruleset it never had",
}

type webhookRates struct {
	From       time.Time     `json:"from"`
	To         time.Time     `json:"to"`
	Source     string        `json:"source"`
	Lines      int           `json:"lines"`
	Split      *webhookSplit `json:"split,omitempty"`
	Deliveries []webhookRate `json:"deliveries"`
}

type webhookSplit struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Source string    `json:"source"`
	Lines  int       `json:"lines"`
	Why    string    `json:"why"`
}

type webhookRate struct {
	Event  string   `json:"event"`
	Action string   `json:"action"`
	Count  int      `json:"count"`
	Hours  mixHours `json:"hours"`
}

func readWebhookRates(path string) (webhookRates, error) {
	var rates webhookRates
	b, err := os.ReadFile(path)
	if err != nil {
		return rates, fmt.Errorf("-rates: %w", err)
	}
	if err := json.Unmarshal(b, &rates); err != nil {
		return rates, fmt.Errorf("-rates %s is not loadgen webhook-rates' file: %w", path, err)
	}
	switch {
	case rates.From.IsZero() || !rates.To.After(rates.From):
		return rates, fmt.Errorf("-rates %s names no day: from %s to %s", path, rates.From, rates.To)
	case rates.Source == "":
		return rates, fmt.Errorf("-rates %s names no source of its deliveries", path)
	case len(rates.Deliveries) == 0:
		return rates, fmt.Errorf("-rates %s holds no delivery", path)
	case rates.Split != nil && strings.TrimSpace(rates.Split.Why) == "":
		return rates, fmt.Errorf("-rates %s is split by the shares of %s to %s and says no reason the named day's own lines give none", path,
			rates.Split.From.UTC().Format(time.RFC3339), rates.Split.To.UTC().Format(time.RFC3339))
	}
	return rates, nil
}

func ratesOfTheMixsDay(rates webhookRates, doc mixDocument) error {
	if rates.From.Equal(doc.Source.From) && rates.To.Equal(doc.Source.To) {
		return nil
	}
	return fmt.Errorf("-rates holds the deliveries of %s to %s, and -mix's named day runs %s to %s: the sender sends the mix's day",
		rates.From.UTC().Format(time.RFC3339), rates.To.UTC().Format(time.RFC3339),
		doc.Source.From.UTC().Format(time.RFC3339), doc.Source.To.UTC().Format(time.RFC3339))
}

type webhookPlan struct {
	sent    []webhookPlanned
	leftOut []webhookLeft
	total   float64
}

type webhookPlanned struct {
	event, action string
	perSecond     float64
}

type webhookLeft struct {
	Event      string `json:"event"`
	Deliveries int    `json:"deliveries"`
	Why        string `json:"why"`
}

func planWebhooks(rates webhookRates, hour string, multiple float64) (webhookPlan, error) {
	var plan webhookPlan
	at, err := webhookHour(rates, hour)
	if err != nil {
		return plan, err
	}
	left := map[string]int{}
	for _, r := range rates.Deliveries {
		if _, ok := webhookBodies[r.Event]; ok {
			perSecond := float64(r.Count) / 86400
			if at >= 0 {
				perSecond = r.Hours[at] / 3600
			}
			perSecond *= multiple
			if perSecond > 0 {
				plan.sent = append(plan.sent, webhookPlanned{event: r.Event, action: r.Action, perSecond: perSecond})
				plan.total += perSecond
			}
			continue
		}
		if _, ok := webhookLeftOut[r.Event]; !ok {
			return plan, fmt.Errorf("-rates holds %d deliveries of the event %q, which the sender neither sends nor leaves out (webhookBodies, webhookLeftOut)", r.Count, r.Event)
		}
		left[r.Event] += r.Count
	}
	for _, event := range slices.Sorted(maps.Keys(left)) {
		plan.leftOut = append(plan.leftOut, webhookLeft{Event: event, Deliveries: left[event], Why: webhookLeftOut[event]})
	}
	slices.SortFunc(plan.sent, func(a, b webhookPlanned) int {
		return strings.Compare(a.event+" "+a.action, b.event+" "+b.action)
	})
	if plan.total == 0 {
		return plan, fmt.Errorf("-rates holds no delivery the sender sends at hour %s", hour)
	}
	return plan, nil
}

func webhookHour(rates webhookRates, hour string) (int, error) {
	switch hour {
	case "day":
		return -1, nil
	case "peak":
		var all mixHours
		for _, r := range rates.Deliveries {
			for h, n := range r.Hours {
				all[h] += n
			}
		}
		return busiestHour(all), nil
	}
	h, err := strconv.Atoi(hour)
	if err != nil || h < 0 || h > 23 || len(hour) != 2 {
		return 0, fmt.Errorf("-hour %q is not day, peak or a UTC hour 00 to 23", hour)
	}
	return h, nil
}

func (p webhookPlan) pick(u float64) webhookPlanned {
	x := u * p.total
	for _, s := range p.sent {
		if x < s.perSecond {
			return s
		}
		x -= s.perSecond
	}
	return p.sent[len(p.sent)-1]
}

func webhookReplicas(heads []prHead, spans map[string]int, copies int) ([][]prHead, error) {
	type slot struct {
		repo, source string
		i            int
	}
	byReplica := make([]map[slot]prHead, copies)
	for k := range byReplica {
		byReplica[k] = map[slot]prHead{}
	}
	seen := map[[3]string]int{}
	for _, h := range heads {
		project, number, err := splitIssueKey(h.IssueKey)
		span := spans[project]
		if h.State != "open" || err != nil || span == 0 {
			continue
		}
		r := (number - 1) / span
		if r >= copies {
			continue
		}
		source := project + "-" + strconv.Itoa(number-r*span)
		key := [3]string{strconv.Itoa(r), h.Repo, source}
		byReplica[r][slot{h.Repo, source, seen[key]}] = h
		seen[key]++
	}
	var slots []slot
	for s := range byReplica[0] {
		held := true
		for k := 1; k < copies; k++ {
			if _, ok := byReplica[k][s]; !ok {
				held = false
				break
			}
		}
		if held {
			slots = append(slots, s)
		}
	}
	if len(slots) == 0 {
		return nil, fmt.Errorf("no open head on an issue of replica 0 has a head on each of replicas 1 to %d: -heads and -copy do not name the replicas of one copy", copies-1)
	}
	slices.SortFunc(slots, func(a, b slot) int {
		return cmp.Or(strings.Compare(a.repo, b.repo), strings.Compare(a.source, b.source), a.i-b.i)
	})
	out := make([][]prHead, copies)
	for k := range out {
		for _, s := range slots {
			out[k] = append(out[k], byReplica[k][s])
		}
	}
	return out, nil
}

type webhooksRecord struct {
	From          time.Time           `json:"from"`
	To            time.Time           `json:"to"`
	Source        string              `json:"source"`
	Hour          string              `json:"hour"`
	RateMultiple  float64             `json:"rate_multiple"`
	Share         float64             `json:"share,omitempty"`
	Copies        int                 `json:"copies"`
	Started       time.Time           `json:"started"`
	Ended         time.Time           `json:"ended"`
	PlannedEnd    time.Time           `json:"planned_end"`
	PlannedRate   float64             `json:"planned_per_second"`
	EndedBy       string              `json:"ended_by"`
	LastSent      *time.Time          `json:"last_sent,omitempty"`
	Split         *webhookSplit       `json:"split,omitempty"`
	Sent          []webhooksSent      `json:"sent"`
	Dropped       int                 `json:"dropped"`
	Minutes       []webhooksMinute    `json:"minutes"`
	Warmup        *webhooksPart       `json:"warmup,omitempty"`
	Window        *webhooksPart       `json:"window,omitempty"`
	MadeUpIDs     int                 `json:"made_up_ids"`
	LeftOut       []webhookLeft       `json:"left_out,omitempty"`
	Deliveries    int                 `json:"deliveries"`
	Answered      map[string]int      `json:"answered"`
	MergeState    *webhooksMergeState `json:"merge_state,omitempty"`
	PhaseReceipts *phaseReceiptLedger `json:"phase_receipts,omitempty"`
	statuses      map[string]*webhooksSent
	byMinute      map[int64]*webhooksMinute
	bySecond      map[int64]webhooksCounts
	mu            sync.Mutex
}

type webhooksMinute struct {
	Minute  time.Time `json:"minute"`
	Due     int       `json:"due"`
	Sent    int       `json:"sent"`
	Dropped int       `json:"dropped"`
}

type webhooksCounts struct {
	Due     int `json:"due"`
	Sent    int `json:"sent"`
	Dropped int `json:"dropped"`
}

type webhooksPart struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	webhooksCounts
	SentPerSecond float64 `json:"sent_per_second"`
}

func (r *webhooksRecord) count(at time.Time, c webhooksCounts) {
	m := r.minuteOf(at)
	m.Due += c.Due
	m.Sent += c.Sent
	m.Dropped += c.Dropped
	if r.bySecond == nil {
		r.bySecond = map[int64]webhooksCounts{}
	}
	r.bySecond[at.Unix()] = r.bySecond[at.Unix()].plus(c)
}

func (c webhooksCounts) plus(d webhooksCounts) webhooksCounts {
	return webhooksCounts{Due: c.Due + d.Due, Sent: c.Sent + d.Sent, Dropped: c.Dropped + d.Dropped}
}

func (r *webhooksRecord) part(from, to time.Time) *webhooksPart {
	p := &webhooksPart{From: from.UTC().Truncate(time.Second), To: to.UTC().Truncate(time.Second)}
	for second, c := range r.bySecond {
		if second >= p.From.Unix() && second < p.To.Unix() {
			p.webhooksCounts = p.plus(c)
		}
	}
	if s := p.To.Sub(p.From).Seconds(); s > 0 {
		p.SentPerSecond = float64(p.Sent) / s
	}
	return p
}

// split counts what the sender made in the warm-up and in the window apart. A run that ended in its
// warm-up has no window, so all of it is the warm-up's.
func (r *webhooksRecord) split(window reportWindow, opened bool) {
	end := r.Ended.Add(time.Second)
	if !opened {
		r.Warmup = r.part(r.Started, end)
		return
	}
	r.Warmup = r.part(r.Started, window.From)
	if window.To.Before(end) {
		end = window.To
	}
	r.Window = r.part(window.From, end)
}

func (r *webhooksRecord) minuteOf(at time.Time) *webhooksMinute {
	minute := at.UTC().Truncate(time.Minute)
	m := r.byMinute[minute.Unix()]
	if m == nil {
		if r.byMinute == nil {
			r.byMinute = map[int64]*webhooksMinute{}
		}
		m = &webhooksMinute{Minute: minute}
		r.byMinute[minute.Unix()] = m
	}
	return m
}

func (r *webhooksRecord) due(at time.Time, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.count(at, webhooksCounts{Due: n})
}

func (r *webhooksRecord) drop(at time.Time, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Dropped += n
	r.count(at, webhooksCounts{Dropped: n})
}

type webhooksMergeState struct {
	Subscribed         int     `json:"subscribed"`
	TriggerShare       float64 `json:"subscribed_trigger_share"`
	BasePushShare      float64 `json:"base_push_share"`
	SubscribedTriggers int     `json:"subscribed_triggers"`
	BasePushes         int     `json:"base_pushes"`
}

type webhooksSent struct {
	Event    string         `json:"event"`
	Action   string         `json:"action"`
	Sent     int            `json:"sent"`
	Answered map[string]int `json:"answered"`
}

func (r *webhooksRecord) add(event, action, answer string, sent time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := event + " " + action
	s := r.statuses[key]
	if s == nil {
		s = &webhooksSent{Event: event, Action: action, Answered: map[string]int{}}
		r.statuses[key] = s
	}
	s.Sent++
	s.Answered[answer]++
	r.Answered[answer]++
	r.Deliveries++
	if sent.IsZero() {
		return
	}
	r.count(sent, webhooksCounts{Sent: 1})
	if r.LastSent == nil || sent.After(*r.LastSent) {
		r.LastSent = &sent
	}
}

type webhookPoster struct {
	client   *http.Client
	listener string
	secret   string
	receipts *phaseReceiptCollector
}

func (p webhookPoster) post(ctx context.Context, d webhookDraw) (answer string, sent time.Time) {
	body, err := json.Marshal(webhookBodies[d.event](d))
	if err != nil {
		return "error", time.Time{}
	}
	var wrote atomic.Int64
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(time.Now().UnixNano())
			}
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, p.listener, strings.NewReader(string(body)))
	if err != nil {
		return "error", time.Time{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitHub-Hookshot/loadgen")
	req.Header.Set("X-GitHub-Event", d.event)
	req.Header.Set("X-GitHub-Delivery", d.guid())
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(p.secret, body))
	if d.event == "status" {
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", webhookStatusApp)
	}
	var receiptID uint64
	if p.receipts != nil {
		receiptID = p.receipts.begin("webhooks", "http-relay", "", d.guid(), time.Now().UTC())
	}
	resp, err := p.client.Do(req)
	receivedAt := time.Now().UTC()
	if receiptID != 0 && resp != nil {
		p.receipts.observed(receiptID, resp.Header.Get("X-Dispatch-Process"), receivedAt)
	}
	answer = "error"
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		answer = strconv.Itoa(resp.StatusCode)
	}
	if w := wrote.Load(); w != 0 {
		sent = time.Unix(0, w).UTC()
	}
	if receiptID != 0 {
		end := sent
		if end.IsZero() {
			end = time.Now().UTC()
		}
		receiptErr := err
		if receiptErr == nil {
			receiptErr = errors.New("consumer not observed")
		}
		p.receipts.finish(receiptID, end, receiptErr)
	}
	return answer, sent
}

type webhookRun struct {
	plan          webhookPlan
	replicas      [][]prHead
	copies        int
	run           int64
	seed          uint64
	inflight      int64
	subscriptions *webhookSubscriptions
	poster        webhookPoster
	sleep         func(context.Context, time.Time) bool
}

var mergeStateTriggers = map[string]bool{"opened": true, "reopened": true, "synchronize": true, "ready_for_review": true, "closed": true}

type webhookSubscriptions struct {
	subscribed, others []int
	triggerShare       float64
	baseShare          float64
}

func newWebhookSubscriptions(rec prSubscribersRecord, replicas [][]prHead) (*webhookSubscriptions, error) {
	held := map[string]bool{}
	for _, s := range rec.Sessions {
		for _, p := range s.PullRequests {
			held[p.key()] = true
		}
	}
	w := &webhookSubscriptions{triggerShare: rec.TriggerShare, baseShare: rec.BasePushShare}
	for j := range replicas[0] {
		all := true
		for _, heads := range replicas {
			all = all && held[prSubscribed{Repo: heads[j].Repo, Number: heads[j].Number}.key()]
		}
		if all {
			w.subscribed = append(w.subscribed, j)
		} else {
			w.others = append(w.others, j)
		}
	}
	if len(w.subscribed) == 0 {
		return nil, fmt.Errorf("-subscribed subscribes none of the heads the sender names on each of its %d replicas: loadgen pr-subscribers' -multiple must be at least -phase-copies", len(replicas))
	}
	return w, nil
}

func (s *webhookSubscriptions) place(r *rand.Rand, planned webhookPlanned, j int) (slot int, subscribed, base bool) {
	switch {
	case planned.event == "push":
		return j, false, r.Float64() < s.baseShare
	case planned.event == "pull_request" && mergeStateTriggers[planned.action]:
		if r.Float64() < s.triggerShare || len(s.others) == 0 {
			return s.subscribed[r.IntN(len(s.subscribed))], true, false
		}
		return s.others[r.IntN(len(s.others))], false, false
	}
	return j, false, false
}

func (w webhookRun) send(ctx context.Context, from, to time.Time, rec *webhooksRecord) {
	r := rand.New(rand.NewPCG(w.seed, w.seed^0x9e3779b97f4a7c15))
	arrivals := mergeArrivals(r, w.plan.total*86400, from, to)
	var wg sync.WaitGroup
	defer wg.Wait()
	var inflight atomic.Int64
	var seq int64
	for i, at := range arrivals {
		planned := w.plan.pick(r.Float64())
		j := r.IntN(len(w.replicas[0]))
		var subscribed, base bool
		if w.subscriptions != nil {
			j, subscribed, base = w.subscriptions.place(r, planned, j)
		}
		if !w.sleep(ctx, at) {
			for _, behind := range arrivals[i:] {
				if behind.After(time.Now()) {
					return
				}
				rec.due(behind, w.copies)
			}
			return
		}
		rec.due(at, w.copies)
		if inflight.Load()+int64(w.copies) > w.inflight {
			rec.drop(at, w.copies)
			seq += int64(w.copies)
			continue
		}
		if rec.MergeState != nil && (subscribed || base) {
			rec.mu.Lock()
			if subscribed {
				rec.MergeState.SubscribedTriggers += w.copies
			} else {
				rec.MergeState.BasePushes += w.copies
			}
			rec.mu.Unlock()
		}
		draws := make([]webhookDraw, w.copies)
		for k := range draws {
			draws[k] = webhookDraw{event: planned.event, action: planned.action, head: w.replicas[k][j], base: base, at: at, run: w.run, seq: seq}
			seq++
			if draws[k].madeUpIDs() {
				rec.mu.Lock()
				rec.MadeUpIDs++
				rec.mu.Unlock()
			}
		}
		inflight.Add(int64(len(draws)))
		for _, d := range draws {
			wg.Go(func() {
				defer inflight.Add(-1)
				answer, sent := w.poster.post(context.WithoutCancel(ctx), d)
				rec.add(d.event, d.action, answer, sent)
			})
		}
	}
}

func runWebhooks(args []string) error {
	fs := newCommandFlagSet("webhooks", "", "")
	listener := fs.String("listener", "", "the copy's listener's GitHub route, http://<listener>/webhook/github (required)")
	secretFile := fs.String("secret-file", "", "file holding the copy's GitHub webhook secret, the listener's ENVOY_GITHUB_WEBHOOK_SECRET, with which each delivery is signed (required)")
	ratesPath := fs.String("rates", "", "the named day's deliveries to production's listener by event and action, loadgen webhook-rates' file (required)")
	mixPath := fs.String("mix", "", "the run's saved mix, whose named day -rates must be of (required)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads: the copy's pull request heads each delivery names (required)")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose project spans place each head on its replica (required)")
	hour := fs.String("hour", "", "the hour of the day whose rates are sent: day (the day's mean), peak (its busiest hour) or a UTC hour 00 to 23 (required)")
	duration := fs.Duration("duration", 0, "how long the deliveries are sent (required)")
	copies := fs.Int("phase-copies", 0, "the pre-window phase's multiple M: each delivery of the day's rate is sent M times at its offset, copy k naming replica k's head, each copy with its own ids (1 names replica 0 alone); it takes no -rate-multiple")
	rateMultiple := fs.Float64("rate-multiple", 1, "the window's multiple: without -phase-copies the deliveries come at this many times the day's rate, each naming a head of any replica")
	share := fs.Float64("share", 1, mixShareUsage+"; the same as the run's")
	seed := fs.Uint64("rng-seed", 1, "the seed of the arrivals and of each delivery's event and head, so one seed sends one schedule")
	subscribedPath := fs.String("subscribed", "", "loadgen pr-subscribers' record: each pull_request delivery of an action that owes a merge-state read names a subscribed pull request at the record's share of the named day, and each push names the base main at the day's share of pushes to a base")
	meta := fs.String("meta", "", "the run's meta.json, whose window parts the record's counts into warmup and window")
	out := fs.String("out", "", "where the record is written (required)")
	probePath := fs.String("phase-probe", "", "serve causal phase event snapshots on this Unix socket until all deliveries finish")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen webhooks -listener <url> -secret-file <path> -rates <file> -mix <file> -heads <seeded-heads.json> -copy <copy.json> -hour <day|peak|HH> -duration <d> [-phase-copies <m> | -rate-multiple <r> [-share <s>]] [-subscribed <pr-subscribers.json>] [-phase-probe <socket>] [-meta <step>/meta.json] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Posts GitHub webhook deliveries to the copy's listener, signed with its secret, at the rate of each event and action")
		_, _ = fmt.Fprintln(fs.Output(), "on the named day of -mix, which -rates must be of, each naming an open pull request head the copy holds, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"from","to","source","hour","rate_multiple","share","copies","started","ended","planned_end","planned_per_second","ended_by","last_sent","sent":[{"event","action","sent","answered"}],"dropped","minutes":[{"minute","due","sent","dropped"}],"made_up_ids","left_out":[{"event","deliveries","why"}],"deliveries","answered",`)
		_, _ = fmt.Fprintln(fs.Output(), `"merge_state":{"subscribed","subscribed_trigger_share","base_push_share","subscribed_triggers","base_pushes"}}, the last with -subscribed.`)
		_, _ = fmt.Fprintln(fs.Output(), "A SIGTERM or SIGINT ends the sending before -duration: each delivery in flight still gets its answer, the record is written, and its ended_by is "+webhooksEndedByStop+", else "+webhooksEndedByPlan+".")
		_, _ = fmt.Fprintln(fs.Output(), "minutes counts for each UTC minute the deliveries that the schedule puts in it, those that left in it, and those of its schedule that were dropped.")
		_, _ = fmt.Fprintln(fs.Output(), `With -meta, warmup and window are each {"from","to","due","sent","dropped","sent_per_second"}, counted in whole UTC seconds: compare the window's sent_per_second with planned_per_second.`)
		_, _ = fmt.Fprintln(fs.Output(), "made_up_ids counts the deliveries that carry a made-up pull request id, since the copy holds none for the head.")
		_, _ = fmt.Fprintln(fs.Output(), "Events: "+strings.Join(slices.Sorted(maps.Keys(webhookBodies)), ", ")+". Left out, with the reason in the record: "+strings.Join(slices.Sorted(maps.Keys(webhookLeftOut)), ", ")+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var secret string
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listener == "":
		return errors.New("-listener is required: the copy's listener's GitHub route")
	case *secretFile == "":
		return errors.New("-secret-file is required: the copy's GitHub webhook secret, with which each delivery is signed")
	case *ratesPath == "" || *mixPath == "" || *headsPath == "" || *copyPath == "":
		return errors.New("-rates, -mix, -heads and -copy are required: the day's deliveries, the mix whose day they must be of, the heads they name and the replicas of the copy")
	case *hour == "":
		return errors.New("-hour is required: day, peak or a UTC hour")
	case *duration <= 0:
		return errors.New("-duration is required: how long the deliveries are sent")
	case *copies < 0:
		return fmt.Errorf("-phase-copies must be at least 1, not %d", *copies)
	case *copies > 0 && *rateMultiple != 1:
		return errors.New("-phase-copies and -rate-multiple are two multiples: the phase sends each delivery -phase-copies times at the day's rate, the window sends at -rate-multiple times it")
	case math.IsNaN(*rateMultiple) || math.IsInf(*rateMultiple, 0) || *rateMultiple <= 0:
		return fmt.Errorf("-rate-multiple must be a number above 0, not %g", *rateMultiple)
	case *out == "":
		return errors.New("-out is required: where the record is written")
	}
	if err := checkMixShare(*share); err != nil {
		return err
	}
	ctx, forget := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer forget()
	if err := readCredentials(credentialFile{"-secret", "-secret-file", *secretFile, &secret}); err != nil {
		return err
	}
	rates, err := readWebhookRates(*ratesPath)
	if err != nil {
		return err
	}
	doc, _, err := readMixFile(*mixPath)
	if err != nil {
		return err
	}
	if err := ratesOfTheMixsDay(rates, doc); err != nil {
		return err
	}
	if err := doc.checkShare(*share); err != nil {
		return err
	}
	if a := doc.Agents; a != nil {
		if err := a.checkPhase(*copies); err != nil {
			return err
		}
		if err := a.checkMultiple("-rate-multiple", *rateMultiple); err != nil {
			return err
		}
		if _, err := a.resolveHour("-hour", *hour); err != nil {
			return err
		}
		*hour = a.Hour.UTC().Format("15")
	}
	plan, err := planWebhooks(rates, *hour, *rateMultiple*(*share))
	if err != nil {
		return err
	}
	heads, err := readMergeHeads(*headsPath)
	if err != nil {
		return err
	}
	rec, _, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	phase := *copies > 0
	group := *copies
	if !phase {
		group = rec.Multiple
	}
	if group > rec.Multiple {
		return fmt.Errorf("-phase-copies %d is above the copy's multiple %d: copy k names replica k's head", *copies, rec.Multiple)
	}
	replicas, err := webhookReplicas(heads, rec.projectSpans(), group)
	if err != nil {
		return err
	}
	sends := *copies
	if !phase {
		replicas, sends = [][]prHead{slices.Concat(replicas...)}, 1
	}
	var subscriptions *webhookSubscriptions
	var mergeState *webhooksMergeState
	if *subscribedPath != "" {
		subscribed, err := readPRSubscribers(*subscribedPath)
		if err != nil {
			return err
		}
		if subscriptions, err = newWebhookSubscriptions(subscribed, replicas); err != nil {
			return err
		}
		mergeState = &webhooksMergeState{Subscribed: len(subscriptions.subscribed) * sends, TriggerShare: subscriptions.triggerShare, BasePushShare: subscriptions.baseShare}
	}
	var receipts *phaseReceiptCollector
	if phase {
		receipts = newPhaseReceiptCollector("webhooks")
	}
	if *probePath != "" {
		probeCtx, cancelProbe := context.WithCancel(context.Background())
		defer cancelProbe()
		stopProbe, ready, err := servePhaseProbe(probeCtx, *probePath)
		if err != nil {
			return err
		}
		defer stopProbe()
		select {
		case <-ready:
		case <-probeCtx.Done():
			return probeCtx.Err()
		}
	}
	client := &http.Client{Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	start := time.Now()
	run := webhookRun{plan: plan, replicas: replicas, copies: sends, run: start.Unix(), seed: *seed, inflight: webhookInflight, subscriptions: subscriptions,
		poster: webhookPoster{client: client, listener: *listener, secret: secret, receipts: receipts}, sleep: sleepUntil}
	record := &webhooksRecord{From: rates.From, To: rates.To, Source: rates.Source, Split: rates.Split, Hour: *hour, RateMultiple: *rateMultiple, Share: doc.recordedShare(*share),
		Copies: sends, Started: start.UTC(), PlannedEnd: start.Add(*duration).UTC(), PlannedRate: plan.total * float64(sends), EndedBy: webhooksEndedByPlan, LeftOut: plan.leftOut, Answered: map[string]int{}, MergeState: mergeState, statuses: map[string]*webhooksSent{}}
	run.send(ctx, start, start.Add(*duration), record)
	record.Ended = time.Now().UTC()
	if ctx.Err() != nil {
		record.EndedBy = webhooksEndedByStop
	}
	if *meta != "" {
		record.split(metaWindow(*meta)())
	}
	if receipts != nil {
		ledger := receipts.snapshot()
		record.PhaseReceipts = &ledger
	}
	for _, key := range slices.Sorted(maps.Keys(record.statuses)) {
		record.Sent = append(record.Sent, *record.statuses[key])
	}
	for _, minute := range slices.Sorted(maps.Keys(record.byMinute)) {
		record.Minutes = append(record.Minutes, *record.byMinute[minute])
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, record); err != nil {
		return err
	}
	lg := newLogger("webhooks")
	lg.Printf("wrote %s: %d deliveries (%d copies each, rate multiple %g, share %g, hour %s), answered %v, %d dropped, ended by its %s", *out, record.Deliveries, sends, *rateMultiple, *share, *hour, record.Answered, record.Dropped, record.EndedBy)
	if record.Deliveries > 0 && record.Answered["200"] == 0 {
		return fmt.Errorf("the listener answered none of %d deliveries 200 (%v): see its log", record.Deliveries, record.Answered)
	}
	return nil
}
