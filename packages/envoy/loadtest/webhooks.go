package main

// loadgen webhooks is the copy's GitHub webhooks: it posts GitHub's deliveries to the copy's
// listener (its GitHub route, /webhook/github), each signed with the copy's webhook secret as
// GitHub signs one (X-Hub-Signature-256), at production's rate of each event and action on the
// named day (loadgen webhook-rates writes it from the listener's delivery lines), each naming a
// repository and a pull request head the copy holds (seeded-heads.json). The listener's GitHub
// route is the only producer of what several background loops owe: the CI events it records (CI
// verify's requests), the envelopes it publishes to the notification stream (the delivery intakes,
// the merge-group cancel's events, the merge window's journal) and the CI lane's.
//
// In the pre-window phase (-copies M) each delivery of the multiple-1 schedule is sent M times at
// its offset, copy k naming replica k's head of the same source head, each copy with its own
// delivery GUID, its own object ids (check run, check suite, workflow run, workflow job, comment,
// review) and its own merge group head, so the listener and the stream keep each copy apart; in
// the window (-rate-multiple R) the deliveries come at R times the day's rate.
//
// Given the pull requests loadgen pr-subscribers subscribes (-subscribed), the deliveries that owe
// a merge-state read (mergestate.Listener.Observe) owe it at the named day's shares: a
// pull_request delivery of an action that owes a read names a subscribed pull request at the
// day's share of those that named one, and a push names the base at the day's share of pushes to
// a base, which owes a read of each subscribed pull request on it. The phase sends each such push
// M times too, as every other delivery: the intakes count each copy, and the merge-state records
// it owes are each pull request's one record, whichever copy owed it.
//
// The rates are of the mix's named day (-mix): rates of any other window are refused.
//
// webhookBodies and webhookLeftOut class every event the listener's GitHub route takes;
// webhooks_test.go derives those events from the route's code (contracts' githubEventKinds and
// the CI lane's events) and fails on one the sender neither sends nor leaves out with its reason.

import (
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

// webhooksFile is the sender's record of a window (webhooksRecord); the phase writes its own.
const webhooksFile = "webhooks.json"

// webhookSender is the login every delivery names as its sender, author and pusher.
const webhookSender = "loadgen-webhooks"

// webhookBase is the base branch of every pull request the sender names, and the branch the
// GitHub fake answers as each one's base.
const webhookBase = "main"

// webhookInflight caps the deliveries in flight at once; an arrival over it is dropped and counted.
const webhookInflight = 256

// webhookDraw is one delivery to build: its event and action, the head it names, whether a push
// is to the base rather than the head's branch, when it is sent, and seq, its place among every
// delivery of the run, from which its delivery GUID and its object ids are made, so no two
// deliveries of a run, the copies of one included, share one.
type webhookDraw struct {
	event, action string
	head          prHead
	base          bool
	at            time.Time
	run           int64
	seq           int64
}

// id is the delivery's n-th object id: a whole number below 2^53, since the listener decodes a
// body's numbers as float64 and a larger id would read as another delivery's.
func (d webhookDraw) id(n int64) int64 {
	return (d.run%1_000_000)*1_000_000_000 + d.seq*8 + n
}

// sha is a sha no head of the copy holds, made of the delivery and what names it.
func (d webhookDraw) sha(what string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("loadgen-webhooks:%d:%d:%s", d.run, d.seq, what))))
}

// guid is the delivery's X-GitHub-Delivery: a GUID in GitHub's 36-character form, which the CI
// lane requires, made of the run and seq.
func (d webhookDraw) guid() string {
	sum := sha1.Sum([]byte(fmt.Sprintf("loadgen-webhooks-delivery:%d:%d", d.run, d.seq)))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// repository is the head's repository under the id the GitHub fake answers for it (githubfake's
// repositoryPayload: the first four bytes of the sha256 of its full name).
func (d webhookDraw) repository() map[string]any {
	owner, name, _ := strings.Cut(d.head.Repo, "/")
	sum := sha256.Sum256([]byte(d.head.Repo))
	return map[string]any{
		"id": int64(binary.BigEndian.Uint32(sum[:4])), "full_name": d.head.Repo, "name": name, "private": false,
		"owner": map[string]any{"login": owner, "type": "Organization"}, "default_branch": webhookBase,
	}
}

func (d webhookDraw) when() string { return d.at.UTC().Format(time.RFC3339) }

func (d webhookDraw) branch() string { return "loadgen-" + strconv.Itoa(d.head.Number) }

func (d webhookDraw) user() map[string]any {
	return map[string]any{"login": webhookSender, "id": 1, "type": "User"}
}

// pullRequests is the head's pull request as a CI object's pull_requests list names it.
func (d webhookDraw) pullRequests() []any {
	return []any{map[string]any{
		"number": d.head.Number,
		"head":   map[string]any{"sha": d.head.SHA, "ref": d.branch(), "repo": map[string]any{"full_name": d.head.Repo}},
		"base":   map[string]any{"ref": webhookBase, "repo": map[string]any{"full_name": d.head.Repo}},
	}}
}

func (d webhookDraw) pullRequest() map[string]any {
	return map[string]any{
		"number": d.head.Number, "title": "loadgen pull request " + strconv.Itoa(d.head.Number), "state": "open",
		"merged": false, "draft": false, "updated_at": d.when(), "user": d.user(),
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", d.head.Repo, d.head.Number),
		"head":     map[string]any{"sha": d.head.SHA, "ref": d.branch(), "repo": map[string]any{"full_name": d.head.Repo}},
		"base":     map[string]any{"ref": webhookBase, "repo": map[string]any{"full_name": d.head.Repo}},
	}
}

// finished is whether action ends its CI object, so the object is completed with a conclusion.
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

// webhookBodies builds the body of each event the sender sends, in the shape the listener's
// route reads (contracts.GithubCIObservations, contracts.GithubEnvelopes, the CI lane): every CI
// object of a pull request's head, so the listener records it in the CI store; a merge group of
// the repository's queue, which the listener publishes; and the other events on the head's pull
// request, which it publishes. No body names the mention trigger, so none fans out to mentions.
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

// webhookLeftOut are the events of the listener's GitHub route the sender sends none of, and why.
var webhookLeftOut = map[string]string{
	"repository":                "an authority event ends what Dispatch's GitHub snippet cache serves for the repository its numeric id names (contracts.DecodeGitHubAuthorityEvent); the copy holds none of production's ids, and one made up would end the cache of a repository the day ended nothing of",
	"installation":              "an authority event ends what Dispatch's GitHub snippet cache serves for each repository of the installation it names deleted or suspended (contracts.DecodeGitHubAuthorityEvent); one made up would end the copy's installations, which the day did not",
	"installation_repositories": "an authority event ends what Dispatch's GitHub snippet cache serves for each repository it names removed from the App (contracts.DecodeGitHubAuthorityEvent); one made up would end repositories of the copy the day kept",
	"github_app_authorization":  "an authority event ends what Dispatch serves a person whose GitHub user id it names revoked (contracts.DecodeGitHubAuthorityEvent); the copy holds none of production's user ids",
}

// webhookRates is a day's deliveries to the listener by event and action, each a count for each
// UTC hour of the day (loadgen webhook-rates), and where they were read. Split, where set, is the
// day whose shares of each event and action split this day's volume, which Source read, and why
// this day's own lines could not give them.
type webhookRates struct {
	From       time.Time     `json:"from"`
	To         time.Time     `json:"to"`
	Source     string        `json:"source"`
	Lines      int           `json:"lines"`
	Split      *webhookSplit `json:"split,omitempty"`
	Deliveries []webhookRate `json:"deliveries"`
}

// webhookSplit is the day whose deliveries by event and action split another day's volume: its
// bounds, where its lines were read and how many there were, and why the named day's own lines
// give no shares, which the report states beside them.
type webhookSplit struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Source string    `json:"source"`
	Lines  int       `json:"lines"`
	Why    string    `json:"why"`
}

// webhookRate is one event and action's deliveries of the day: in all and in each UTC hour.
type webhookRate struct {
	Event  string   `json:"event"`
	Action string   `json:"action"`
	Count  int      `json:"count"`
	Hours  mixHours `json:"hours"`
}

// readWebhookRates reads -rates, refusing a file that names no day, no source or no delivery, and
// one split by another day's shares that says no reason.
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

// ratesOfTheMixsDay refuses rates of another window than the named day of the mix doc, [From, To)
// as mix-fetch read it: the sender stands for that day's deliveries.
func ratesOfTheMixsDay(rates webhookRates, doc mixDocument) error {
	if rates.From.Equal(doc.Source.From) && rates.To.Equal(doc.Source.To) {
		return nil
	}
	return fmt.Errorf("-rates holds the deliveries of %s to %s, and -mix's named day runs %s to %s: the sender sends the mix's day",
		rates.From.UTC().Format(time.RFC3339), rates.To.UTC().Format(time.RFC3339),
		doc.Source.From.UTC().Format(time.RFC3339), doc.Source.To.UTC().Format(time.RFC3339))
}

// webhookPlan is what a run sends: each event and action's rate a second at the run's hour and
// multiple, the deliveries of the day it leaves out with why, and the run's total rate.
type webhookPlan struct {
	sent    []webhookPlanned
	leftOut []webhookLeft
	total   float64
}

type webhookPlanned struct {
	event, action string
	perSecond     float64
}

// webhookLeft is an event of the day's record the sender sends none of: its deliveries that day
// and why.
type webhookLeft struct {
	Event      string `json:"event"`
	Deliveries int    `json:"deliveries"`
	Why        string `json:"why"`
}

// planWebhooks is the plan of rates at hour (day for the day's mean, peak for its busiest hour,
// or a UTC hour 0 to 23) times multiple. An event of the record that is neither sent nor left
// out is refused, naming it: the record holds a delivery the route takes that the sender has no
// body for.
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

// webhookHour is the hour of the day the rates are read at: -1 for the day's mean, the busiest
// hour for peak, or the UTC hour given.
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

// pick is the planned event and action at u in [0, 1), by rate.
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

// webhookReplicas are the copy's open heads by replica, aligned: replicas[k][j] is replica k's
// head of the source head replicas[0][j]. A head is placed by its issue's key, replica r of P-n
// being P-(n + r*N_P) (the copy's project spans); the j-th head of a repository on a source issue
// is replica k's j-th head of that repository on the same issue's replica k. A head on no issue,
// or of a project the copy did not multiply, has no replica the sender can name and is left out,
// as is a source head some replica below copies holds none of.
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

// webhooksRecord is the sender's record: the day and source of its rates, the hour and multiple
// it sent them at, the copies of each delivery, when it sent, and each event and action's
// deliveries sent and how the listener answered them, each event of the day it sent none of, and,
// given the subscribed pull requests, what it sent of the deliveries that owe a merge-state read.
type webhooksRecord struct {
	From         time.Time           `json:"from"`
	To           time.Time           `json:"to"`
	Source       string              `json:"source"`
	Hour         string              `json:"hour"`
	RateMultiple float64             `json:"rate_multiple"`
	Copies       int                 `json:"copies"`
	Started      time.Time           `json:"started"`
	Ended        time.Time           `json:"ended"`
	LastSent     *time.Time          `json:"last_sent,omitempty"`
	Split        *webhookSplit       `json:"split,omitempty"`
	Sent         []webhooksSent      `json:"sent"`
	Dropped      int                 `json:"dropped"`
	LeftOut      []webhookLeft       `json:"left_out,omitempty"`
	Deliveries   int                 `json:"deliveries"`
	Answered     map[string]int      `json:"answered"`
	MergeState   *webhooksMergeState `json:"merge_state,omitempty"`
	statuses     map[string]*webhooksSent
	mu           sync.Mutex
}

// webhooksMergeState is what the sender sent of the deliveries that owe a merge-state read: the
// subscribed pull requests it names, the shares it sent at, and the pull_request deliveries that
// named a subscribed one and the pushes to the base.
type webhooksMergeState struct {
	Subscribed         int     `json:"subscribed"`
	TriggerShare       float64 `json:"subscribed_trigger_share"`
	BasePushShare      float64 `json:"base_push_share"`
	SubscribedTriggers int     `json:"subscribed_triggers"`
	BasePushes         int     `json:"base_pushes"`
}

// webhooksSent is one event and action's deliveries and the listener's answers to them, by
// status, transport failures as "error".
type webhooksSent struct {
	Event    string         `json:"event"`
	Action   string         `json:"action"`
	Sent     int            `json:"sent"`
	Answered map[string]int `json:"answered"`
}

func (r *webhooksRecord) add(event, action, answer string, at time.Time) {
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
	if r.LastSent == nil || at.After(*r.LastSent) {
		last := at
		r.LastSent = &last
	}
}

// webhookPoster posts one signed delivery and answers the listener's status, or "error".
type webhookPoster struct {
	client   *http.Client
	listener string
	secret   string
}

func (p webhookPoster) post(ctx context.Context, d webhookDraw) string {
	body, err := json.Marshal(webhookBodies[d.event](d))
	if err != nil {
		return "error"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.listener, strings.NewReader(string(body)))
	if err != nil {
		return "error"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitHub-Hookshot/loadgen")
	req.Header.Set("X-GitHub-Event", d.event)
	req.Header.Set("X-GitHub-Delivery", d.guid())
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(p.secret, body))
	resp, err := p.client.Do(req)
	if err != nil {
		return "error"
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return strconv.Itoa(resp.StatusCode)
}

// webhookRun is one run of the sender: its plan, the heads it names (by replica, aligned, for
// copies above 1), the copies of each delivery, the run's id, the arrivals' seed, the deliveries
// it holds in flight at most, and where the deliveries that owe a merge-state read go, if any.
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

// mergeStateTriggers are the pull_request actions on which the listener owes a read of the pull
// request (mergestate's parseTrigger): a new head, one reopened, a push to it, one leaving draft,
// and a close. An edit owes one only where it moves the base, which the sender's edits do not.
var mergeStateTriggers = map[string]bool{"opened": true, "reopened": true, "synchronize": true, "ready_for_review": true, "closed": true}

// webhookSubscriptions is where the deliveries that owe a merge-state read go, given the pull
// requests loadgen pr-subscribers subscribes: the slots of the sender's heads subscribed on every
// replica it sends to and the other slots, and the named day's shares, of the pull_request
// deliveries of a trigger action those that named a subscribed pull request, and of the pushes
// those to a base.
type webhookSubscriptions struct {
	subscribed, others []int
	triggerShare       float64
	baseShare          float64
}

// newWebhookSubscriptions finds rec's subscribed pull requests among replicas, the heads the
// sender names. A record that subscribes no slot on every replica is refused.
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

// place is where a draw of planned at slot j goes: a pull_request delivery of a trigger action to
// a subscribed slot at the trigger share and to another slot otherwise, which subscribed says;
// a push to the base at the base share, which base says; any other draw to j.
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

// send sends the deliveries whose arrivals fall in [from, to), each arrival's copies together at
// its offset, and records each answer in rec. An arrival whose copies would pass the in-flight
// cap is dropped whole, so no arrival reaches some replicas and not others. The copies of a push
// to the base go one after another: each owes a read of every subscribed pull request on the one
// base, so copies at once would race one another for the same merge-state records, which no
// day's single push does.
func (w webhookRun) send(ctx context.Context, from, to time.Time, rec *webhooksRecord) {
	r := rand.New(rand.NewPCG(w.seed, w.seed^0x9e3779b97f4a7c15))
	arrivals := mergeArrivals(r, w.plan.total*86400, from, to)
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
		if !w.sleep(ctx, at) {
			return
		}
		if inflight.Load()+int64(w.copies) > w.inflight {
			rec.mu.Lock()
			rec.Dropped += w.copies
			rec.mu.Unlock()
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
		}
		inflight.Add(int64(len(draws)))
		if base {
			wg.Go(func() {
				for _, d := range draws {
					rec.add(d.event, d.action, w.poster.post(ctx, d), d.at)
					inflight.Add(-1)
				}
			})
			continue
		}
		for _, d := range draws {
			wg.Go(func() {
				defer inflight.Add(-1)
				rec.add(d.event, d.action, w.poster.post(ctx, d), d.at)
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
	seed := fs.Uint64("rng-seed", 1, "the seed of the arrivals and of each delivery's event and head, so one seed sends one schedule")
	subscribedPath := fs.String("subscribed", "", "loadgen pr-subscribers' record: each pull_request delivery of an action that owes a merge-state read names a subscribed pull request at the record's share of the named day, and each push names the base main at the day's share of pushes to a base")
	out := fs.String("out", "", "where the record is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen webhooks -listener <url> -secret-file <path> -rates <file> -mix <file> -heads <seeded-heads.json> -copy <copy.json> -hour <day|peak|HH> -duration <d> [-phase-copies <m> | -rate-multiple <r>] [-subscribed <pr-subscribers.json>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Posts GitHub webhook deliveries to the copy's listener, signed with its secret, at the rate of each event and action")
		_, _ = fmt.Fprintln(fs.Output(), "on the named day of -mix, which -rates must be of, each naming an open pull request head the copy holds, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"from","to","source","hour","rate_multiple","copies","started","ended","last_sent","sent":[{"event","action","sent","answered"}],"dropped","left_out":[{"event","deliveries","why"}],"deliveries","answered",`)
		_, _ = fmt.Fprintln(fs.Output(), `"merge_state":{"subscribed","subscribed_trigger_share","base_push_share","subscribed_triggers","base_pushes"}}, the last with -subscribed.`)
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
	plan, err := planWebhooks(rates, *hour, *rateMultiple)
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
		// The window names a head of any replica, each delivery once.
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
	start := time.Now()
	run := webhookRun{plan: plan, replicas: replicas, copies: sends, run: start.Unix(), seed: *seed, inflight: webhookInflight, subscriptions: subscriptions,
		poster: webhookPoster{client: &http.Client{Timeout: 30 * time.Second}, listener: *listener, secret: secret}, sleep: sleepUntil}
	record := &webhooksRecord{From: rates.From, To: rates.To, Source: rates.Source, Split: rates.Split, Hour: *hour, RateMultiple: *rateMultiple,
		Copies: sends, Started: start.UTC(), LeftOut: plan.leftOut, Answered: map[string]int{}, MergeState: mergeState, statuses: map[string]*webhooksSent{}}
	run.send(context.Background(), start, start.Add(*duration), record)
	record.Ended = time.Now().UTC()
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
	lg := newLogger("webhooks")
	lg.Printf("wrote %s: %d deliveries (%d copies each, rate multiple %g, hour %s), answered %v, %d dropped", *out, record.Deliveries, sends, *rateMultiple, *hour, record.Answered, record.Dropped)
	if record.Deliveries > 0 && record.Answered["200"] == 0 {
		return fmt.Errorf("the listener answered none of %d deliveries 200 (%v): see its log", record.Deliveries, record.Answered)
	}
	return nil
}
