package envoyload

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

func profileWebhookPayload(hook ProfileWebhook, id string, at time.Time) ([]byte, error) {
	if hook.recipe == nil || id == "" {
		return nil, fmt.Errorf("profile webhook: recipe and delivery identity are required")
	}
	recipe := hook.recipe
	if hook.Route == "slack" && !recipe.notifying {
		return nil, fmt.Errorf("profile webhook: a valid Slack callback needs an explicit retry source to avoid a new notification")
	}
	if recipe.target < 1 || recipe.serial < 0 {
		return nil, fmt.Errorf("profile webhook: invalid target %d or serial %d", recipe.target, recipe.serial)
	}
	if hook.Route == "slack" {
		if hook.Event != "event_callback" || recipe.action != "" {
			return nil, fmt.Errorf("profile webhook: unsupported Slack event %q action %q notifying=%t", hook.Event, recipe.action, recipe.notifying)
		}
		channel := fmt.Sprintf("C%d", recipe.target)
		ts := fmt.Sprintf("%d.%06d", at.Unix(), at.Nanosecond()/1000)
		return json.Marshal(map[string]any{
			"type": "event_callback", "team_id": "TPROFILE", "event_id": id, "event_time": at.Unix(),
			"event": map[string]any{
				"type": "message", "user": "UPROFILE", "channel": channel,
				"text": "Profile callback", "ts": ts, "event_ts": ts, "channel_type": "channel",
			},
		})
	}
	if hook.Route != "github" {
		return nil, fmt.Errorf("profile webhook: unsupported route %q", hook.Route)
	}
	if recipe.notifying {
		if peakWebhookSubject(hook.Event, recipe.action, recipe.target) == "" {
			return nil, fmt.Errorf("profile webhook: event %q action %q has no notifying branch", hook.Event, recipe.action)
		}
	} else if hook.Event != "check_run" && hook.Event != "check_suite" && hook.Event != "workflow_run" {
		return nil, fmt.Errorf("profile webhook: event %q has no nonnotifying branch", hook.Event)
	}
	allowed := false
	for _, action := range peakActions(hook.Event, recipe.notifying) {
		if action.name == recipe.action {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, fmt.Errorf("profile webhook: unsupported %s action %q", hook.Event, recipe.action)
	}

	digest := sha256Hex([]byte(id))
	head := digest[:40]
	previous := sha256Hex([]byte(id + "/before"))[:40]
	object, err := strconv.ParseUint(digest[40:53], 16, 64)
	if err != nil {
		return nil, fmt.Errorf("profile webhook identity: %w", err)
	}
	object++
	number := strconv.Itoa(recipe.target)
	stamp := at.UTC().Format(time.RFC3339Nano)
	started := at.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	const repositoryURL = "https://github.com/example-org/profile-repo"
	const repositoryAPI = "https://api.github.com/repos/example-org/profile-repo"
	user := map[string]any{"id": 2, "login": "profile-sender", "type": "User", "html_url": "https://github.com/profile-sender"}
	repository := map[string]any{
		"id": 1, "name": "profile-repo", "full_name": "example-org/profile-repo", "private": false,
		"owner":          map[string]any{"id": 3, "login": "example-org", "type": "Organization"},
		"default_branch": "main", "html_url": repositoryURL, "url": repositoryAPI, "pushed_at": at.Unix(),
	}
	body := map[string]any{"repository": repository, "sender": user}
	if recipe.action != "none" {
		body["action"] = recipe.action
	}

	switch hook.Event {
	case "check_run", "check_suite":
		status := "queued"
		var conclusion any
		if recipe.action == "completed" {
			status, conclusion = "completed", "success"
		}
		app := map[string]any{"id": 15368, "slug": "github-actions", "name": "GitHub Actions"}
		suite := map[string]any{
			"id": object + 1, "head_sha": head, "head_branch": "feature/profile", "pull_requests": []any{},
			"app": app, "status": status, "conclusion": conclusion, "latest_check_runs_count": 0,
			"before": previous, "after": head, "created_at": started, "updated_at": stamp,
			"url": fmt.Sprintf("%s/check-suites/%d", repositoryAPI, object+1),
		}
		if hook.Event == "check_suite" {
			body["check_suite"] = suite
			break
		}
		if recipe.notifying {
			suite["head_branch"] = "main"
			suite["latest_check_runs_count"] = 1
		}
		jobURL := fmt.Sprintf("%s/actions/runs/%s/job/%d", repositoryURL, number, object)
		check := map[string]any{
			"id": object, "name": "profile-check-" + id, "head_sha": head,
			"app": app, "check_suite": suite, "pull_requests": []any{}, "status": status, "conclusion": conclusion,
			"html_url": jobURL, "details_url": jobURL,
			"url":        fmt.Sprintf("%s/check-runs/%d", repositoryAPI, object),
			"started_at": nil, "completed_at": nil,
			"output": map[string]any{"title": nil, "summary": nil, "text": nil, "annotations_count": 0},
		}
		if recipe.action == "completed" {
			check["started_at"], check["completed_at"] = started, stamp
		}
		body["check_run"] = check

	case "workflow_run":
		status := recipe.action
		if recipe.action == "requested" {
			status = "queued"
		}
		var conclusion any
		if recipe.action == "completed" {
			conclusion = "success"
		}
		event := "workflow_dispatch"
		pulls := []any{}
		if !recipe.notifying {
			event = "pull_request"
			pulls = append(pulls, map[string]any{
				"id": object + 2, "number": 1, "url": repositoryAPI + "/pulls/1",
				"head": map[string]any{"sha": head, "ref": "feature/profile", "repo": repository},
				"base": map[string]any{"sha": previous, "ref": "main", "repo": repository},
			})
		}
		body["workflow_run"] = map[string]any{
			"id": object, "check_suite_id": object + 1, "workflow_id": recipe.target, "name": "Profile workflow",
			"path": ".github/workflows/profile-" + number + ".yaml", "run_attempt": 1, "run_number": recipe.serial + 1,
			"event": event, "pull_requests": pulls, "status": status, "conclusion": conclusion,
			"head_sha": head, "head_branch": "feature/profile", "head_repository": repository,
			"repository": repository, "actor": user, "triggering_actor": user,
			"created_at": started, "run_started_at": started, "updated_at": stamp,
			"html_url": fmt.Sprintf("%s/actions/runs/%d", repositoryURL, object),
			"url":      fmt.Sprintf("%s/actions/runs/%d", repositoryAPI, object),
		}

	case "push":
		commit := map[string]any{
			"id": head, "tree_id": previous, "message": "Profile branch update", "timestamp": stamp,
			"url":       repositoryURL + "/commit/" + head,
			"author":    map[string]string{"name": "profile-sender", "email": "profile@example.invalid", "username": "profile-sender"},
			"committer": map[string]string{"name": "profile-sender", "email": "profile@example.invalid", "username": "profile-sender"},
			"added":     []string{}, "modified": []string{"README.md"}, "removed": []string{},
		}
		body["ref"], body["before"], body["after"] = "refs/heads/profile-"+number, previous, head
		body["created"], body["deleted"], body["forced"] = false, false, false
		body["compare"] = repositoryURL + "/compare/" + previous + "..." + head
		body["pusher"] = map[string]string{"name": "profile-sender", "email": "profile@example.invalid"}
		body["head_commit"], body["commits"] = commit, []any{commit}

	case "pull_request", "pull_request_review", "pull_request_review_comment":
		pullURL := repositoryURL + "/pull/" + number
		pull := map[string]any{
			"id": object + 2, "number": recipe.target, "title": "Profile pull request", "body": "Profile body without mention",
			"state": "open", "draft": false, "merged": false, "merged_at": nil, "merged_by": nil,
			"merge_commit_sha": nil, "closed_at": nil, "created_at": started, "updated_at": stamp,
			"user": user, "html_url": pullURL, "url": repositoryAPI + "/pulls/" + number,
			"head": map[string]any{"sha": head, "ref": "feature/profile", "repo": repository, "user": user},
			"base": map[string]any{"sha": previous, "ref": "main", "repo": repository},
		}
		body["pull_request"] = pull
		switch hook.Event {
		case "pull_request":
			body["number"] = recipe.target
			switch recipe.action {
			case "closed":
				pull["state"], pull["closed_at"] = "closed", stamp
			case "synchronize":
				body["before"], body["after"] = previous, head
			case "edited":
				body["changes"] = map[string]any{"title": map[string]string{"from": "Earlier profile title"}}
			case "dequeued":
				body["reason"] = "MANUAL"
			case "labeled":
				label := map[string]any{"id": object + 3, "name": "profile", "color": "000000", "default": false}
				body["label"], pull["labels"] = label, []any{label}
			case "review_requested":
				reviewer := map[string]any{"id": 4, "login": "profile-reviewer", "type": "User"}
				body["requested_reviewer"], pull["requested_reviewers"] = reviewer, []any{reviewer}
			}
		case "pull_request_review":
			state := "approved"
			if recipe.action == "dismissed" {
				state = "dismissed"
			}
			body["review"] = map[string]any{
				"id": object + 3, "state": state, "body": "Profile review without mention", "user": user,
				"submitted_at": stamp, "commit_id": head,
				"html_url":         fmt.Sprintf("%s#pullrequestreview-%d", pullURL, object+3),
				"pull_request_url": repositoryAPI + "/pulls/" + number, "author_association": "MEMBER",
			}
			if recipe.action == "edited" {
				body["changes"] = map[string]any{"body": map[string]string{"from": "Earlier profile review"}}
			}
		case "pull_request_review_comment":
			body["comment"] = map[string]any{
				"id": object + 3, "body": "Profile comment without mention", "user": user,
				"html_url":   fmt.Sprintf("%s#discussion_r%d", pullURL, object+3),
				"created_at": started, "updated_at": stamp, "path": "README.md", "line": 1, "side": "RIGHT",
				"original_line": 1, "commit_id": head, "original_commit_id": head, "pull_request_review_id": object + 4,
				"diff_hunk": "@@ -1 +1 @@\n-Previous\n+Profile", "pull_request_url": repositoryAPI + "/pulls/" + number,
			}
		}

	case "issues", "issue_comment":
		issueURL := repositoryURL + "/issues/" + number
		issue := map[string]any{
			"id": object + 2, "number": recipe.target, "title": "Profile issue", "body": "Profile issue without mention",
			"state": "open", "user": user, "html_url": issueURL, "url": repositoryAPI + "/issues/" + number,
			"created_at": started, "updated_at": stamp, "closed_at": nil, "labels": []any{},
		}
		body["issue"] = issue
		if hook.Event == "issues" {
			if recipe.action == "closed" {
				issue["state"], issue["closed_at"], issue["state_reason"] = "closed", stamp, "completed"
			} else if recipe.action == "edited" {
				body["changes"] = map[string]any{"title": map[string]string{"from": "Earlier profile issue"}}
			}
		} else {
			body["comment"] = map[string]any{
				"id": object + 3, "body": "Profile comment without mention", "user": user,
				"html_url":   fmt.Sprintf("%s#issuecomment-%d", issueURL, object+3),
				"url":        fmt.Sprintf("%s/issues/comments/%d", repositoryAPI, object+3),
				"created_at": started, "updated_at": stamp, "issue_url": repositoryAPI + "/issues/" + number,
			}
			if recipe.action == "edited" {
				body["changes"] = map[string]any{"body": map[string]string{"from": "Earlier profile comment"}}
			}
		}

	case "merge_group":
		body["sender"] = map[string]any{"login": "profile-sender", "type": "Bot", "id": 2}
		body["merge_group"] = map[string]any{
			"head_sha": head, "base_sha": previous, "base_ref": "refs/heads/main",
			"head_ref": "refs/heads/gh-readonly-queue/main/pr-" + number + "-" + previous,
			"head_commit": map[string]any{
				"id": head, "tree_id": previous, "message": "Profile merge group", "timestamp": stamp,
				"author":    map[string]string{"name": "profile-sender", "email": "profile@example.invalid"},
				"committer": map[string]string{"name": "GitHub", "email": "noreply@github.com"},
			},
		}
		if recipe.action == "destroyed" {
			body["reason"] = "merged"
		}
	}
	return json.Marshal(body)
}
