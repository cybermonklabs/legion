package main

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type historyIndex struct {
	defaults map[string]string
	commits  map[string]map[string]githubfake.Commit
	pulls    map[string]map[int]githubfake.Pull
}

func newHistoryIndex(h githubfake.History) *historyIndex {
	idx := &historyIndex{defaults: map[string]string{}, commits: map[string]map[string]githubfake.Commit{}, pulls: map[string]map[int]githubfake.Pull{}}
	for _, r := range h.Repositories {
		idx.defaults[r.Repository] = r.DefaultBranch
		commits := make(map[string]githubfake.Commit, len(r.Commits))
		for _, c := range r.Commits {
			commits[c.SHA] = c
		}
		pulls := make(map[int]githubfake.Pull, len(r.Pulls))
		for _, p := range r.Pulls {
			pulls[p.Number] = p
		}
		idx.commits[r.Repository], idx.pulls[r.Repository] = commits, pulls
	}
	return idx
}

func (idx *historyIndex) commit(repo, sha string) (githubfake.Commit, error) {
	c, ok := idx.commits[repo][sha]
	if !ok {
		return githubfake.Commit{}, fmt.Errorf("the history of %s holds no commit %s", repo, sha)
	}
	return c, nil
}

func (idx *historyIndex) pull(repo string, number int) (githubfake.Pull, error) {
	p, ok := idx.pulls[repo][number]
	if !ok {
		return githubfake.Pull{}, fmt.Errorf("the history of %s holds no pull request #%d", repo, number)
	}
	return p, nil
}

type historyDelivery struct {
	event, guid, lane string
	body              []byte
}

func historyGUID(parts ...string) string {
	sum := sha1.Sum([]byte("loadgen-results-history-delivery\x00" + strings.Join(parts, "\x00")))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func historySender() map[string]any {
	return map[string]any{"login": historyAuthor, "id": 1, "type": "User"}
}

func historyTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func historyPullURL(repo string, number int) string {
	return "https://github.com/" + repo + "/pull/" + strconv.Itoa(number)
}

func historyCommitPayload(repo string, c githubfake.Commit) map[string]any {
	person := map[string]any{"name": historyAuthor, "email": historyAuthor + "@users.noreply.github.com", "username": historyAuthor}
	return map[string]any{
		"id": c.SHA, "tree_id": historyPlanSHA(repo, "tree "+c.SHA), "distinct": true, "message": c.Message, "timestamp": historyTime(c.At),
		"url": "https://github.com/" + repo + "/commit/" + c.SHA, "author": person, "committer": person,
		"added": []any{}, "removed": []any{}, "modified": []any{},
	}
}

func (e historyEvent) lane() string {
	if e.Kind == "push" {
		return e.Repo + "@" + e.Ref
	}
	return e.Repo + "#" + strconv.Itoa(e.Number)
}

func historyEventBody(idx *historyIndex, e historyEvent, sent time.Time) (map[string]any, error) {
	defaultBranch, ok := idx.defaults[e.Repo]
	if !ok {
		return nil, fmt.Errorf("the history holds no repository %s", e.Repo)
	}
	at := e.At
	if at.IsZero() {
		at = sent
	}
	repository := githubRepositoryPayload(e.Repo, defaultBranch)
	switch e.Kind {
	case "pull_request":
		pull, err := idx.pull(e.Repo, e.Number)
		if err != nil {
			return nil, err
		}
		pr, err := historyPullPayload(idx, e, pull, at, sent)
		if err != nil {
			return nil, err
		}
		return map[string]any{"action": e.Action, "number": e.Number, "pull_request": pr, "repository": repository, "sender": historySender()}, nil
	case "push":
		commits := make([]any, 0, len(e.Commits))
		var head map[string]any
		for _, sha := range e.Commits {
			c, err := idx.commit(e.Repo, sha)
			if err != nil {
				return nil, err
			}
			head = historyCommitPayload(e.Repo, c)
			commits = append(commits, head)
		}
		repository["pushed_at"] = sent.Unix()
		return map[string]any{"ref": e.Ref, "before": e.Before, "after": e.After, "created": false, "deleted": false, "forced": e.Forced,
			"base_ref": nil, "compare": "https://github.com/" + e.Repo + "/compare/" + e.Before + "..." + e.After,
			"commits": commits, "head_commit": head, "repository": repository, "pusher": map[string]any{"name": historyAuthor},
			"sender": historySender()}, nil
	case "merge_group":
		c, err := idx.commit(e.Repo, e.HeadSHA)
		if err != nil {
			return nil, err
		}
		head := historyCommitPayload(e.Repo, c)
		return map[string]any{"action": e.Action, "repository": repository, "sender": historySender(), "merge_group": map[string]any{
			"head_sha": e.HeadSHA, "head_ref": fmt.Sprintf("refs/heads/gh-readonly-queue/%s/pr-%d-%s", e.Ref, e.Number, e.BaseSHA),
			"base_sha": e.BaseSHA, "base_ref": "refs/heads/" + e.Ref,
			"head_commit": map[string]any{"id": c.SHA, "tree_id": head["tree_id"], "message": c.Message, "timestamp": head["timestamp"],
				"author": head["author"], "committer": head["committer"]},
		}}, nil
	}
	return nil, fmt.Errorf("the plan names an event of kind %q, which historyEventBody builds no body for", e.Kind)
}

func historyPullPayload(idx *historyIndex, e historyEvent, pull githubfake.Pull, at, sent time.Time) (map[string]any, error) {
	head := pull.Commits[len(pull.Commits)-1]
	first, err := idx.commit(e.Repo, pull.Commits[0])
	if err != nil {
		return nil, err
	}
	created := first.At
	base := e.BaseSHA
	if base == "" && len(first.Parents) > 0 {
		base = first.Parents[0]
	}
	repo := map[string]any{"full_name": e.Repo, "name": e.Repo[strings.IndexByte(e.Repo, '/')+1:]}
	pr := map[string]any{
		"number": pull.Number, "title": pull.Title, "body": "", "state": "open", "draft": false, "locked": false,
		"merged": false, "merged_at": nil, "merge_commit_sha": nil, "merged_by": nil, "closed_at": nil,
		"user": map[string]any{"login": pull.Author, "type": "User"}, "html_url": historyPullURL(e.Repo, pull.Number),
		"created_at": historyTime(created), "updated_at": historyTime(sent), "labels": []any{},
		"head": map[string]any{"ref": pull.HeadRef, "sha": head, "repo": repo},
		"base": map[string]any{"ref": pull.BaseRef, "sha": base, "repo": repo},
	}
	if e.Action == "closed" {
		pr["state"], pr["closed_at"] = "closed", historyTime(at)
	}
	if e.Merged {
		pr["merged"], pr["merged_at"], pr["merge_commit_sha"] = true, historyTime(at), e.MergeCommit
		pr["merged_by"] = map[string]any{"login": pull.Author, "type": "User"}
	}
	return pr, nil
}

func historyCIDeliveries(ci githubfake.HeadCI, pull githubfake.Pull, defaultBranch string) ([]historyDelivery, error) {
	if len(ci.Runs) == 0 {
		return nil, nil
	}
	repository := githubRepositoryPayload(ci.Repository, defaultBranch)
	repo := map[string]any{"full_name": ci.Repository, "name": ci.Repository[strings.IndexByte(ci.Repository, '/')+1:]}
	pulls := []any{map[string]any{"number": pull.Number, "url": "https://api.github.com/repos/" + ci.Repository + "/pulls/" + strconv.Itoa(pull.Number),
		"head": map[string]any{"ref": pull.HeadRef, "sha": ci.SHA, "repo": repo},
		"base": map[string]any{"ref": pull.BaseRef, "repo": repo}}}
	lane := ci.Repository + "@" + ci.SHA
	var out []historyDelivery
	add := func(event, id string, body map[string]any) error {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		out = append(out, historyDelivery{event: event, guid: historyGUID("ci", ci.Repository, ci.SHA, event, id), lane: lane, body: b})
		return nil
	}
	for _, run := range ci.Runs {
		app := map[string]any{"id": run.AppID, "slug": run.AppSlug, "name": "GitHub Actions"}
		if err := add("check_run", strconv.FormatInt(run.ID, 10), map[string]any{"action": "completed", "repository": repository, "sender": historySender(),
			"check_run": map[string]any{
				"id": run.ID, "name": run.Name, "head_sha": ci.SHA, "status": run.Status, "conclusion": run.Conclusion,
				"started_at": historyTime(run.StartedAt), "completed_at": historyTime(run.CompletedAt), "details_url": run.URL,
				"output":      map[string]any{"title": run.Title, "summary": run.Summary, "text": nil, "annotations_count": 0},
				"check_suite": map[string]any{"id": run.CheckSuiteID, "head_branch": pull.HeadRef, "head_sha": ci.SHA},
				"app":         app, "pull_requests": pulls,
			}}); err != nil {
			return nil, err
		}
	}
	first := ci.Runs[0]
	app := map[string]any{"id": first.AppID, "slug": first.AppSlug, "name": "GitHub Actions"}
	suite := strconv.FormatInt(ci.Suite, 10)
	if err := add("check_suite", suite, map[string]any{"action": "completed", "repository": repository, "sender": historySender(),
		"check_suite": map[string]any{
			"id": ci.Suite, "head_sha": ci.SHA, "head_branch": pull.HeadRef, "after": ci.SHA, "status": "completed", "conclusion": "success",
			"app": app, "latest_check_runs_count": len(ci.Runs), "pull_requests": pulls,
			"created_at": historyTime(ci.Made), "updated_at": historyTime(ci.Completed),
		}}); err != nil {
		return nil, err
	}
	if err := add("workflow_run", suite, map[string]any{"action": "completed", "repository": repository, "sender": historySender(),
		"workflow": map[string]any{"id": ci.Suite, "name": "ci", "path": ci.WorkflowPath},
		"workflow_run": map[string]any{
			"id": ci.Suite, "name": "ci", "path": ci.WorkflowPath, "run_attempt": 1, "check_suite_id": ci.Suite,
			"head_sha": ci.SHA, "head_branch": pull.HeadRef, "event": "pull_request", "status": "completed", "conclusion": "success",
			"created_at": historyTime(ci.Made), "run_started_at": historyTime(ci.Made), "updated_at": historyTime(ci.Completed),
			"html_url": ci.RunURL(), "pull_requests": pulls, "repository": repository, "head_repository": repository,
		}}); err != nil {
		return nil, err
	}
	return out, nil
}

func historyEventDelivery(idx *historyIndex, e historyEvent, phase string, n int, sent time.Time) (historyDelivery, error) {
	body, err := historyEventBody(idx, e, sent)
	if err != nil {
		return historyDelivery{}, err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return historyDelivery{}, err
	}
	return historyDelivery{event: e.Kind, guid: historyGUID(phase, strconv.Itoa(n), e.Kind, e.Repo), lane: e.lane(), body: b}, nil
}
