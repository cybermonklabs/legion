package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"flag"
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

const webhookMaxInFlight = 4096

const webhookUnrecordedMaxInFlight = 256

// GitHub names in each delivery the App whose webhook it calls. The listener takes a commit status
// from this App's webhook alone (webhook.WithStatusApp), and answers 200 to one from any other
// without recording it.
const webhookTargetApp = "5341305"

type webhookDraw struct {
	event, action string
	head          prHead
	base          bool
	at            time.Time
	run           int64
	twice         bool
	large         int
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
		"merged": false, "merge_commit_sha": nil, "draft": false, "updated_at": d.when(), "user": d.user(),
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", d.head.Repo, d.head.Number),
		"head":     map[string]any{"sha": d.head.SHA, "ref": d.branch(), "repo": map[string]any{"full_name": d.head.Repo}},
		"base":     map[string]any{"ref": webhookBase, "sha": githubfake.BranchSHA(d.head.Repo, webhookBase), "repo": map[string]any{"id": repositoryID, "full_name": d.head.Repo}},
	}
}

func (d webhookDraw) title() string {
	_, _, title := d.head.identity()
	return title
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
			"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", d.head.Repo, d.id(2), d.id(0)),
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
			"latest_check_runs_count": 0,
		}}
	},
	"workflow_run": func(d webhookDraw) map[string]any {
		status, conclusion := ciStatus(d.action)
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(),
			"workflow": map[string]any{"id": 1, "name": "ci", "path": ".github/workflows/ci.yaml"},
			"workflow_run": map[string]any{
				"id": d.id(2), "check_suite_id": d.id(1), "name": "ci", "display_title": d.title(), "path": ".github/workflows/ci.yaml", "head_sha": d.head.SHA, "head_branch": d.branch(),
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
		body := map[string]any{"action": d.action, "number": d.head.Number, "pull_request": d.pullRequest(), "repository": d.repository(), "sender": d.user()}
		if d.action == "synchronize" {
			body["before"], body["after"] = d.sha("former head"), d.head.SHA
		}
		return body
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
				"commit_id": d.head.SHA, "submitted_at": d.when(), "user": d.user(),
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d#pullrequestreview-%d", d.head.Repo, d.head.Number, d.id(5))}}
	},
	"pull_request_review_comment": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "pull_request": d.pullRequest(),
			"comment": map[string]any{"id": d.id(4), "pull_request_review_id": d.id(5), "body": "loadgen review comment " + strconv.FormatInt(d.seq, 10),
				"commit_id": d.head.SHA, "path": "README.md", "line": 1, "user": d.user(), "created_at": d.when(), "updated_at": d.when(),
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d#discussion_r%d", d.head.Repo, d.head.Number, d.id(4))}}
	},
	"push": func(d webhookDraw) map[string]any {
		after := d.sha("push")
		ref, before := "refs/heads/"+d.branch(), d.head.SHA
		if d.base {
			ref, before = "refs/heads/"+webhookBase, d.sha("base")
		}
		repository := d.repository()
		repository["pushed_at"] = d.at.Unix()
		return map[string]any{"ref": ref, "before": before, "after": after, "created": false, "deleted": false,
			"compare": fmt.Sprintf("https://github.com/%s/compare/%s...%s", d.head.Repo, before, after),
			"forced":  false, "repository": repository, "sender": d.user(), "pusher": map[string]any{"name": webhookSender},
			"commits":     []any{map[string]any{"id": after, "message": "loadgen push", "timestamp": d.when()}},
			"head_commit": map[string]any{"id": after, "message": "loadgen push", "timestamp": d.when()}}
	},
	"issues": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(), "issue": map[string]any{
			"id": d.id(6), "number": d.head.Number, "title": "loadgen issue " + strconv.Itoa(d.head.Number), "state": "open", "body": nil,
			"updated_at": d.when(), "user": d.user(), "html_url": fmt.Sprintf("https://github.com/%s/issues/%d", d.head.Repo, d.head.Number)}}
	},
	"sub_issues": func(d webhookDraw) map[string]any {
		return map[string]any{"action": d.action, "repository": d.repository(), "sender": d.user(),
			"parent_issue_id": d.id(6), "sub_issue_id": d.id(7),
			"parent_issue": map[string]any{"id": d.id(6), "number": d.head.Number, "title": "loadgen issue", "state": "open"},
			"sub_issue":    map[string]any{"id": d.id(7), "number": d.head.Number, "title": "loadgen sub-issue", "state": "open"}}
	},
}

var webhookLeftOut = map[string]string{
	"ping":                      "GitHub sends one when a webhook is made or its settings change, and the listener publishes nothing of it; the day's rates hold none for the sender to space",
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
	b := webhookRatesDefault
	if path != "" {
		var err error
		if b, err = os.ReadFile(path); err != nil {
			return rates, fmt.Errorf("-rates: %w", err)
		}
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
	peak    *webhooksPeak
}

type webhooksPeak struct {
	Hour       string  `json:"hour"`
	Deliveries float64 `json:"deliveries"`
	PerSecond  float64 `json:"per_second"`
}

func (p *webhooksPeak) named(hour string) string {
	if p == nil || hour != mixHourPeak {
		return hour
	}
	return fmt.Sprintf("%s (%s UTC, %.0f deliveries, shared among the events by the whole day's counts)", hour, p.Hour, p.Deliveries)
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
	peak, atPeak := webhookPeakHour(rates)
	perSecond, err := webhookHour(hour, atPeak)
	if err != nil {
		return plan, err
	}
	left := map[string]int{}
	for _, r := range rates.Deliveries {
		if _, ok := webhookBodies[r.Event]; ok {
			if rate := atPeak(r); rate > 0 {
				peak.PerSecond += rate
			}
			if rate := perSecond(r) * multiple; rate > 0 {
				plan.sent = append(plan.sent, webhookPlanned{event: r.Event, action: r.Action, perSecond: rate})
				plan.total += rate
			}
			continue
		}
		if _, ok := webhookLeftOut[r.Event]; !ok {
			return plan, fmt.Errorf("-rates holds %d deliveries of the event %q, which the sender neither sends nor leaves out (webhookBodies, webhookLeftOut)", r.Count, r.Event)
		}
		left[r.Event] += r.Count
	}
	if peak.PerSecond > 0 {
		plan.peak = &peak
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

func webhookPeakHour(rates webhookRates) (peak webhooksPeak, perSecond func(webhookRate) float64) {
	var all mixHours
	day := 0
	for _, r := range rates.Deliveries {
		day += r.Count
		for h, n := range r.Hours {
			all[h] += n
		}
	}
	at := busiestHour(all)
	return webhooksPeak{Hour: fmt.Sprintf("%02d", at), Deliveries: all[at]},
		func(r webhookRate) float64 { return all[at] / 3600 * float64(r.Count) / float64(day) }
}

func webhookHour(hour string, atPeak func(webhookRate) float64) (perSecond func(webhookRate) float64, err error) {
	switch hour {
	case mixHourDay:
		return func(r webhookRate) float64 { return float64(r.Count) / 86400 }, nil
	case mixHourPeak:
		return atPeak, nil
	}
	h, err := strconv.Atoi(hour)
	if err != nil || h < 0 || h > 23 || len(hour) != 2 {
		return nil, fmt.Errorf("-hour %q is not day, peak or a UTC hour 00 to 23", hour)
	}
	return func(r webhookRate) float64 { return r.Hours[h] / 3600 }, nil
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
	Peak          *webhooksPeak       `json:"peak,omitempty"`
	RateMultiple  float64             `json:"rate_multiple"`
	PlannedRate   float64             `json:"planned_per_second"`
	Share         float64             `json:"share,omitempty"`
	Twice         *webhooksTwice      `json:"twice,omitempty"`
	Large         *webhooksLarge      `json:"large,omitempty"`
	Answers       *webhooksAnswers    `json:"answers,omitempty"`
	Copies        int                 `json:"copies"`
	Started       time.Time           `json:"started"`
	PlannedUntil  time.Time           `json:"planned_until"`
	Ended         time.Time           `json:"ended"`
	LastSent      *time.Time          `json:"last_sent,omitempty"`
	Split         *webhookSplit       `json:"split,omitempty"`
	Sent          []webhooksSent      `json:"sent"`
	Dropped       int                 `json:"dropped"`
	MaxInFlight   int                 `json:"max_in_flight"`
	MadeUpIDs     int                 `json:"made_up_ids"`
	LeftOut       []webhookLeft       `json:"left_out,omitempty"`
	Attempts      int                 `json:"attempts"`
	Deliveries    int                 `json:"deliveries"`
	Acked         int                 `json:"acked"`
	Answered      map[string]int      `json:"answered"`
	Bodies        *webhooksBodies     `json:"bodies"`
	Minutes       []webhooksMinute    `json:"minutes"`
	Waiting       *webhooksWaiting    `json:"waiting"`
	MergeState    *webhooksMergeState `json:"merge_state,omitempty"`
	PhaseReceipts *phaseReceiptLedger `json:"phase_receipts,omitempty"`
	statuses      map[string]*webhooksSent
	mu            sync.Mutex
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
	Attempts int            `json:"attempts"`
	Sent     int            `json:"sent"`
	Acked    int            `json:"acked"`
	Answered map[string]int `json:"answered"`
}

type webhooksMinute struct {
	Minute  time.Time `json:"minute"`
	Planned int       `json:"planned"`
	Sent    int       `json:"sent"`
	Acked   int       `json:"acked"`
	Dropped int       `json:"dropped"`
}

func (r *webhooksRecord) minutesThrough(at time.Time) {
	for next := r.Started.Add(time.Duration(len(r.Minutes)) * time.Minute); !next.After(at); next = next.Add(time.Minute) {
		r.Minutes = append(r.Minutes, webhooksMinute{Minute: next})
	}
}

func (r *webhooksRecord) minuteOf(planned time.Time) *webhooksMinute {
	r.minutesThrough(planned)
	return &r.Minutes[planned.Sub(r.Started)/time.Minute]
}

func (r *webhooksRecord) plan(at time.Time, copies int, dropped bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.minuteOf(at)
	m.Planned += copies
	if dropped {
		m.Dropped += copies
		r.Dropped += copies
	}
}

func (r *webhooksRecord) endPlanning(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.PlannedUntil = at.UTC()
	r.minutesThrough(at.Add(-time.Nanosecond))
}

func (r *webhooksRecord) add(d webhookDraw, answer string, sent time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := d.event + " " + d.action
	s := r.statuses[key]
	if s == nil {
		s = &webhooksSent{Event: d.event, Action: d.action, Answered: map[string]int{}}
		r.statuses[key] = s
	}
	s.Attempts++
	r.Attempts++
	s.Answered[answer]++
	r.Answered[answer]++
	m := r.minuteOf(d.at)
	if !sent.IsZero() {
		s.Sent++
		m.Sent++
		r.Deliveries++
		if d.madeUpIDs() {
			r.MadeUpIDs++
		}
		if r.LastSent == nil || sent.After(*r.LastSent) {
			r.LastSent = &sent
		}
	}
	if acknowledged(answer) {
		s.Acked++
		m.Acked++
		r.Acked++
		if r.Large != nil && d.large > 0 {
			r.Large.Acked++
		}
	}
}

func newWebhookClient(maxInFlight int) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns, transport.MaxIdleConnsPerHost = maxInFlight, maxInFlight
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

type webhookPoster struct {
	client      *http.Client
	listener    string
	secret      string
	slack       string
	slackSecret string
	receipts    *phaseReceiptCollector
	bodies      *webhookBodyCounts
}

func (p webhookPoster) signed(ctx context.Context, d webhookDraw) (*http.Request, int, error) {
	if d.event == webhookSlackEvent {
		body, err := webhookSlackBody(d)
		if err != nil {
			return nil, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.slack, bytes.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		signSlack(req, p.slackSecret, body, time.Now())
		return req, len(body), nil
	}
	body, err := webhookBody(d)
	if err != nil {
		return nil, 0, err
	}
	if d.large > 0 {
		if body, err = enlargeWebhook(body, d.large); err != nil {
			return nil, 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.listener, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	signGitHub(req, p.secret, d.event, d.guid(), body)
	return req, len(body), nil
}

func signGitHub(req *http.Request, secret, event, delivery string, body []byte) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitHub-Hookshot/loadgen")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(secret, body))
	req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", webhookTargetApp)
}

func (p webhookPoster) post(ctx context.Context, d webhookDraw) (answer string, sent time.Time) {
	var wrote atomic.Int64
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(time.Now().UnixNano())
			}
		},
	}
	req, size, err := p.signed(httptrace.WithClientTrace(ctx, trace), d)
	if err != nil {
		return "error", time.Time{}
	}
	var receiptID uint64
	if p.receipts != nil {
		receiptID = p.receipts.begin("webhooks", "http-relay", "", d.deliveryID(), time.Now().UTC())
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
		if d.event != webhookSlackEvent {
			p.bodies.add(d.event, size)
		}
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
	twiceShare    float64
	largeShare    float64
	largeBytes    int
	accepted      *acceptedLog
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
	marks := rand.New(rand.NewPCG(w.seed, w.seed^0xd1b54a32d192ed03))
	arrivals := mergeArrivals(r, w.plan.total*86400, from, to)
	rec.Started = from.UTC()
	requests := context.WithoutCancel(ctx)
	due := func(at time.Time) bool {
		if w.sleep(ctx, at) {
			return true
		}
		stopped := time.Now()
		if at.Before(stopped) {
			stopped = at
		}
		rec.endPlanning(stopped)
		return false
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	var inflight atomic.Int64
	var seq int64
	for _, at := range arrivals {
		planned := w.plan.pick(r.Float64())
		j := r.IntN(len(w.replicas[0]))
		var subscribed, base bool
		if w.subscriptions != nil {
			j, subscribed, base = w.subscriptions.place(r, planned, j)
		}
		if !due(at) {
			return
		}
		draws := make([]webhookDraw, w.copies)
		for k := range draws {
			draws[k] = webhookDraw{event: planned.event, action: planned.action, head: w.replicas[k][j], base: base, at: at, run: w.run, seq: seq}
			draws[k].twice = marks.Float64() < w.twiceShare
			if marks.Float64() < w.largeShare && planned.event != webhookSlackEvent {
				draws[k].large = w.largeBytes
			}
			seq++
		}
		dropped := inflight.Load()+int64(w.copies) > w.inflight
		rec.plan(at, w.copies, dropped)
		rec.planMarks(draws)
		if dropped {
			for _, d := range draws {
				w.accepted.without2xx(d, "dropped", "")
			}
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
		inflight.Add(int64(len(draws)))
		for _, d := range draws {
			wg.Go(func() {
				began := time.Now()
				var again string
				var second sync.WaitGroup
				if d.twice {
					second.Go(func() {
						poster := w.poster
						poster.receipts, poster.bodies = nil, nil
						var sent time.Time
						again, sent = poster.post(requests, d)
						rec.addTwice(again, sent)
						w.accepted.answered(d, again, began, 2)
					})
				}
				answer, sent := w.poster.post(requests, d)
				rec.add(d, answer, sent)
				w.accepted.answered(d, answer, began, 1)
				inflight.Add(-1)
				second.Wait()
				if !acknowledged(answer) && !acknowledged(again) {
					w.accepted.without2xx(d, answer, again)
				}
			})
		}
	}
	if due(to) {
		rec.endPlanning(to)
	}
}

type copiedWebhooks struct {
	mix, heads, copy    string
	copies              int
	rateMultiple, share float64
	rateGiven           bool
}

func (c copiedWebhooks) load(rates webhookRates, hour string) (doc mixDocument, plan webhookPlan, replicas [][]prHead, err error) {
	if doc, _, err = readMixFile(c.mix); err != nil {
		return doc, plan, nil, err
	}
	if err := ratesOfTheMixsDay(rates, doc); err != nil {
		return doc, plan, nil, err
	}
	if err := doc.checkShare(c.share); err != nil {
		return doc, plan, nil, err
	}
	if a := doc.Agents; a != nil {
		if err := a.checkPhase(c.copies); err != nil {
			return doc, plan, nil, err
		}
		if !c.rateGiven {
			return doc, plan, nil, fmt.Errorf("-rate-multiple is required: -mix holds a load by agents, whose multiple %g is of its requests, and the deliveries have a multiple of their own", a.Multiple)
		}
		if hour == mixHourDay {
			return doc, plan, nil, fmt.Errorf("-hour %s: -mix holds a load by agents of the one hour %s, and the day's mean is no hour's deliveries; give %s or a UTC hour 00 to 23",
				hour, a.Hour.UTC().Format(time.RFC3339), mixHourPeak)
		}
	}
	if plan, err = planWebhooks(rates, hour, c.rateMultiple*c.share); err != nil {
		return doc, plan, nil, err
	}
	heads, err := readMergeHeads(c.heads)
	if err != nil {
		return doc, plan, nil, err
	}
	rec, _, err := readCopyRecordPath(c.copy)
	if err != nil {
		return doc, plan, nil, err
	}
	group := cmp.Or(c.copies, rec.Multiple)
	if group > rec.Multiple {
		return doc, plan, nil, fmt.Errorf("-phase-copies %d is above the copy's multiple %d: copy k names replica k's head", c.copies, rec.Multiple)
	}
	if replicas, err = webhookReplicas(heads, rec.projectSpans(), group); err != nil {
		return doc, plan, nil, err
	}
	if c.copies == 0 {
		replicas = [][]prHead{slices.Concat(replicas...)}
	}
	return doc, plan, replicas, nil
}

func runWebhooks(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return sendWebhooks(ctx, args)
}

func sendWebhooks(ctx context.Context, args []string) error {
	fs := newCommandFlagSet("webhooks", "", "")
	listener := fs.String("listener", "", "the copy's listener's GitHub route, http://<listener>/webhook/github (required)")
	secretFile := fs.String("secret-file", "", "file holding the copy's GitHub webhook secret, the listener's ENVOY_GITHUB_WEBHOOK_SECRET, with which each delivery is signed (required)")
	ratesPath := fs.String("rates", "", "the named day's deliveries to production's listener by event and action, loadgen webhook-rates' file (required; with -made-heads the default is the binary's webhook-rates-2026-11-30.json)")
	mixPath := fs.String("mix", "", "the run's saved mix, whose named day -rates must be of (required without -made-heads)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads: the copy's pull request heads each delivery names (required without -made-heads)")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose project spans place each head on its replica (required without -made-heads)")
	var made madeWebhooks
	fs.IntVar(&made.heads, "made-heads", 0, "send without a copy: each delivery names one of this many made-up pull request heads, the first ones of loadgen intake-fill, in place of -mix, -heads and -copy")
	fs.Float64Var(&made.ci, "ci-rate", 0, "with -made-heads: how many check_run, check_suite, status, workflow_job and workflow_run deliveries are sent a second, in the proportions of -rates")
	fs.Float64Var(&made.other, "other-rate", 0, "with -made-heads: how many deliveries of GitHub's other events are sent a second, in the proportions of -rates")
	slackURL := fs.String("slack-listener", "", "the Slack route, http://<listener>/webhook/slack, for -slack-rate's events")
	slackSecretFile := fs.String("slack-secret-file", "", "file holding the Slack signing secret, the listener's ENVOY_SLACK_SIGNING_SECRET")
	slackRate := fs.Float64("slack-rate", 0, "how many Slack message events are sent a second beside GitHub's deliveries, each signed as Slack's v0 form says; they count as the event slack in the record")
	hour := fs.String("hour", "", "the hour of the day whose rates are sent, which need not be the hour of -mix's requests: day (the day's mean; refused with a load by agents), peak (the hour with the most deliveries over all events, its total shared among them by the whole day's counts) or a UTC hour 00 to 23, each event at its own count of that hour (required)")
	duration := fs.Duration("duration", 0, "the longest time deliveries are planned for: SIGTERM or SIGINT ends the planning sooner (required)")
	copies := fs.Int("phase-copies", 0, "the pre-window phase's multiple M: each delivery of the day's rate is sent M times at its offset, copy k naming replica k's head, each copy with its own ids (1 names replica 0 alone); it takes no -rate-multiple")
	rateMultiple := fs.Float64("rate-multiple", 1, "the window's multiple: without -phase-copies the deliveries come at this many times the rate of -hour, each naming a head of any replica; required with a load by agents, and not held to that load's own multiple, which is of its requests")
	share := fs.Float64("share", 1, mixShareUsage+"; the same as the run's")
	seed := fs.Uint64("rng-seed", 1, "the seed of the arrivals and of each delivery's event and head, so one seed sends one schedule")
	subscribedPath := fs.String("subscribed", "", "loadgen pr-subscribers' record: each pull_request delivery of an action that owes a merge-state read names a subscribed pull request at the record's share of the named day, and each push names the base main at the day's share of pushes to a base")
	maxInFlight := fs.Int("max-in-flight", webhookMaxInFlight, "the most deliveries that wait for an answer at once, each on a connection of its own: one due above it is dropped, planned and not sent")
	twiceShare := fs.Float64("twice-share", 0, "the share, from 0 to under 1, of the deliveries that are posted twice at the same moment, with one id and one body; the record counts the second posts under twice alone, and they take no place of -max-in-flight")
	largeShare := fs.Float64("large-share", 0, "the share, from 0 to under 1, of the deliveries whose body is filled up to -large-bytes")
	largeBytes := fs.Int("large-bytes", 0, "with -large-share, required: the bytes that each such body is filled up to")
	acceptedPath := fs.String("accepted", "", "where one JSON line is written for each 2xx answer; with it the record also holds the answer times and, by second, the deliveries that got no 2xx on any post. A write that fails ends the sender with an error")
	unacceptedPath := fs.String("unaccepted", "", "with -accepted: where one JSON line is written for each delivery that got no 2xx on any post; the record then also holds the answer times of each route")
	natsURL := fs.String("nats", "", "the copy's NATS, on which the deliveries waiting for Dispatch's intake are read at the start, each minute and after the last answer; without it the record says that nothing was read")
	out := fs.String("out", "", "where the record is written (required)")
	probePath := fs.String("phase-probe", "", "serve causal phase event snapshots on this Unix socket until all deliveries finish")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen webhooks -listener <url> -secret-file <path> {-rates <file> -mix <file> -heads <seeded-heads.json> -copy <copy.json> [-phase-copies <m> | -rate-multiple <r> [-share <s>]] [-subscribed <pr-subscribers.json>] | -made-heads <n> [-rates <file>] [-ci-rate <r>] [-other-rate <r>]} -hour <day|peak|HH> -duration <d> [-slack-listener <url> -slack-secret-file <path> -slack-rate <r>] [-max-in-flight <n>] [-twice-share <s>] [-large-share <s> -large-bytes <n>] [-accepted <file> [-unaccepted <file>]] [-nats <url>] [-phase-probe <socket>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Posts GitHub webhook deliveries to the copy's listener, signed with its secret, at the rate of each event and action")
		_, _ = fmt.Fprintln(fs.Output(), "on the named day of -mix, which -rates must be of, each naming an open pull request head the copy holds. It plans")
		_, _ = fmt.Fprintln(fs.Output(), "deliveries for -duration or until SIGTERM or SIGINT, waits for the answer of each request in flight, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"from","to","source","hour","peak":{"hour","deliveries","per_second"},"rate_multiple","planned_per_second","share","copies","started","planned_until","ended","last_sent","sent":[{"event","action","attempts","sent","acked","answered"}],"dropped","max_in_flight","made_up_ids","left_out":[{"event","deliveries","why"}],"attempts","deliveries","acked","answered",`)
		_, _ = fmt.Fprintln(fs.Output(), `"bodies":{"mean_bytes","production_mean_bytes","production_mean_source","events":[{"event","sent","mean_bytes","production":{"median","mean"}}],"events_source"},`)
		_, _ = fmt.Fprintln(fs.Output(), `"minutes":[{"minute","planned","sent","acked","dropped"}],"waiting":{"not_read","readings":[{"at","consumers":{<consumer>:{"not_delivered","unacknowledged","not_read"}}}]},`)
		_, _ = fmt.Fprintln(fs.Output(), `"merge_state":{"subscribed","subscribed_trigger_share","base_push_share","subscribed_triggers","base_pushes"}}, the last with -subscribed.`)
		_, _ = fmt.Fprintln(fs.Output(), "peak names the hour with the most deliveries over all events, whichever hour -hour sends: deliveries is its total in -rates, and per_second the rate of the events that are sent once that")
		_, _ = fmt.Fprintln(fs.Output(), "total is shared by the whole day's counts, before -rate-multiple and -share. It is left out when -rates holds no delivery by hour. planned_per_second is the planned rate of GitHub's deliveries, every copy counted.")
		_, _ = fmt.Fprintln(fs.Output(), `With -twice-share it adds "twice":{"share","planned","sent","answers"}, with -large-share "large":{"share","bytes","planned","acked"}, and with -accepted`)
		_, _ = fmt.Fprintln(fs.Output(), `"answers":{"ms":{"n","p50","p90","p95","p99","max"},"without_2xx":[{"second","answers"}]}: the times of the first posts that got an answer, and the deliveries`)
		_, _ = fmt.Fprintln(fs.Output(), "without a 2xx on any post, in the second they were planned for, by the first post's status, error or dropped. Neither share changes which deliveries a seed sends, or when.")
		_, _ = fmt.Fprintln(fs.Output(), `Each line of -accepted is {"id","event","at","attempt","twice"}: attempt 2 is the second post, and twice marks a delivery that is posted twice.`)
		_, _ = fmt.Fprintln(fs.Output(), `A Slack event's line also has "route":"slack", and its id is the event_id. Each line of -unaccepted is {"id","route","event","planned","at","answer","again"}: answer is the`)
		_, _ = fmt.Fprintln(fs.Output(), `first post's status, error or dropped, and again the second post's. With -unaccepted "answers" also holds "routes":{<github|slack>:{"ms","longest_wait_ms"}}: the times of all`)
		_, _ = fmt.Fprintln(fs.Output(), "posts that got an answer, and the longest time that a post waited, one that got no answer included.")
		_, _ = fmt.Fprintln(fs.Output(), "minutes runs from started, and counts a delivery in the minute it was planned for: planned counts every copy, and one dropped at max_in_flight is planned and not sent.")
		_, _ = fmt.Fprintln(fs.Output(), "waiting gives, for each consumer of Dispatch's intake ("+strings.Join(webhookIntakeConsumers, ", ")+"), the messages not delivered to it yet and those it has not acknowledged, or why they were not read.")
		_, _ = fmt.Fprintln(fs.Output(), "attempts includes failed dials and writes; deliveries and each event's sent count complete HTTP writes, including a lost reply; acked counts 2xx answers. answered preserves every status and transport error.")
		_, _ = fmt.Fprintln(fs.Output(), "merge_state subscribed_triggers and base_pushes count attempted deliveries. last_sent is the latest complete transport write, not a consumer receipt. Records without attempts use the older attempt counts for deliveries and sent.")
		_, _ = fmt.Fprintln(fs.Output(), "made_up_ids counts the deliveries that carry a made-up pull request id, since the copy holds none for the head.")
		_, _ = fmt.Fprintln(fs.Output(), "Events: "+strings.Join(slices.Sorted(maps.Keys(webhookBodies)), ", ")+". Left out, with the reason in the record: "+strings.Join(slices.Sorted(maps.Keys(webhookLeftOut)), ", ")+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	rateGiven := false
	fs.Visit(func(f *flag.Flag) { rateGiven = rateGiven || f.Name == "rate-multiple" })
	var secret string
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listener == "":
		return errors.New("-listener is required: the copy's listener's GitHub route")
	case *secretFile == "":
		return errors.New("-secret-file is required: the copy's GitHub webhook secret, with which each delivery is signed")
	case made.heads == 0 && (*ratesPath == "" || *mixPath == "" || *headsPath == "" || *copyPath == ""):
		return errors.New("-rates, -mix, -heads and -copy are required without -made-heads: the day's deliveries, the mix whose day they must be of, the heads they name and the replicas of the copy")
	case *unacceptedPath != "" && *acceptedPath == "":
		return errors.New("-unaccepted needs -accepted: the two files together hold each delivery")
	case *hour == "":
		return errors.New("-hour is required: day, peak or a UTC hour")
	case *duration <= 0:
		return errors.New("-duration is required: the longest time deliveries are planned for")
	case *copies < 0:
		return fmt.Errorf("-phase-copies must be at least 1, not %d", *copies)
	case *copies > 0 && *rateMultiple != 1:
		return errors.New("-phase-copies and -rate-multiple are two multiples: the phase sends each delivery -phase-copies times at the day's rate, the window sends at -rate-multiple times it")
	case math.IsNaN(*rateMultiple) || math.IsInf(*rateMultiple, 0) || *rateMultiple <= 0:
		return fmt.Errorf("-rate-multiple must be a number above 0, not %g", *rateMultiple)
	case *maxInFlight < max(*copies, 1):
		return fmt.Errorf("-max-in-flight must be at least %d, the copies of one delivery, not %d", max(*copies, 1), *maxInFlight)
	case *out == "":
		return errors.New("-out is required: where the record is written")
	}
	if err := checkMixShare(*share); err != nil {
		return err
	}
	if err := checkWebhookMarks(*twiceShare, *largeShare, *largeBytes); err != nil {
		return err
	}
	if err := made.check(map[string]bool{"-mix": *mixPath != "", "-heads": *headsPath != "", "-copy": *copyPath != "", "-subscribed": *subscribedPath != "",
		"-phase-copies": *copies != 0, "-rate-multiple": *rateMultiple != 1, "-share": *share != 1}); err != nil {
		return err
	}
	if err := checkSlackRate(*slackURL, *slackSecretFile, *slackRate); err != nil {
		return err
	}
	var slackSecret string
	if err := readCredentials(credentialFile{"-secret", "-secret-file", *secretFile, &secret},
		credentialFile{"-slack-secret", "-slack-secret-file", *slackSecretFile, &slackSecret}); err != nil {
		return err
	}
	rates, err := readWebhookRates(*ratesPath)
	if err != nil {
		return err
	}
	var doc mixDocument
	var plan webhookPlan
	var replicas [][]prHead
	if made.heads > 0 {
		plan, replicas, err = made.load(rates, *hour)
	} else {
		doc, plan, replicas, err = copiedWebhooks{mix: *mixPath, heads: *headsPath, copy: *copyPath, copies: *copies, rateMultiple: *rateMultiple, share: *share, rateGiven: rateGiven}.load(rates, *hour)
	}
	if err != nil {
		return err
	}
	planned := plan.total
	if *slackRate > 0 {
		plan.sent = append(plan.sent, webhookPlanned{event: webhookSlackEvent, action: "message", perSecond: *slackRate})
		plan.total += *slackRate
	}
	phase := *copies > 0
	sends := max(*copies, 1)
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
		case <-ctx.Done():
		}
	}
	if _, err := webhookExamples(); err != nil {
		return err
	}
	client := newWebhookClient(*maxInFlight)
	defer client.CloseIdleConnections()
	endReadings := func() *webhooksWaiting { return &webhooksWaiting{NotRead: webhooksNoNATS} }
	if *natsURL != "" {
		endReadings = watchWebhookIntakes(func() webhooksWaitingReading { return readWebhookIntakes(*natsURL) })
	}
	var accepted *acceptedLog
	if *acceptedPath != "" {
		planning, endPlanning := context.WithCancel(ctx)
		defer endPlanning()
		if accepted, err = createAcceptedLog(*acceptedPath, endPlanning); err != nil {
			return err
		}
		if *unacceptedPath != "" {
			if err := accepted.nameUnaccepted(*unacceptedPath); err != nil {
				return err
			}
		}
		ctx = planning
	}
	bodies := &webhookBodyCounts{}
	start := time.Now()
	run := webhookRun{plan: plan, replicas: replicas, copies: sends, run: start.Unix(), seed: *seed, inflight: int64(*maxInFlight), subscriptions: subscriptions,
		twiceShare: *twiceShare, largeShare: *largeShare, largeBytes: *largeBytes, accepted: accepted,
		poster: webhookPoster{client: client, listener: *listener, secret: secret, slack: *slackURL, slackSecret: slackSecret, receipts: receipts, bodies: bodies}, sleep: sleepUntil}
	record := &webhooksRecord{From: rates.From, To: rates.To, Source: rates.Source, Split: rates.Split, Hour: *hour, Peak: plan.peak, RateMultiple: *rateMultiple, Share: doc.recordedShare(*share),
		PlannedRate: planned * float64(sends), Copies: sends, MaxInFlight: *maxInFlight, LeftOut: plan.leftOut, Answered: map[string]int{}, MergeState: mergeState, statuses: map[string]*webhooksSent{}}
	if *twiceShare > 0 {
		record.Twice = &webhooksTwice{Share: *twiceShare, Answers: map[string]int{}}
	}
	if *largeShare > 0 {
		record.Large = &webhooksLarge{Share: *largeShare, Bytes: *largeBytes}
	}
	run.send(ctx, start, start.Add(*duration), record)
	record.Ended = time.Now().UTC()
	record.Waiting = endReadings()
	record.Bodies = bodies.record()
	var acceptedErr error
	if accepted != nil {
		record.Answers, acceptedErr = accepted.close()
	}
	if receipts != nil {
		ledger := receipts.snapshot()
		record.PhaseReceipts = &ledger
	}
	for _, key := range slices.Sorted(maps.Keys(record.statuses)) {
		record.Sent = append(record.Sent, *record.statuses[key])
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, record); err != nil {
		return err
	}
	if acceptedErr != nil {
		return acceptedErr
	}
	lg := newLogger("webhooks")
	lg.Printf("wrote %s: %d attempts, %d complete delivery writes, %d acknowledged (%d copies each, rate multiple %g, share %g, hour %s), answered %v, %d dropped",
		*out, record.Attempts, record.Deliveries, record.Acked, sends, *rateMultiple, *share, plan.peak.named(*hour), record.Answered, record.Dropped)
	if record.Attempts > 0 && record.Answered["200"] == 0 {
		return fmt.Errorf("the listener answered none of %d delivery attempts 200 (%v): see its log", record.Attempts, record.Answered)
	}
	return nil
}
