package prepush

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// PullRequest is the branch's open pull request, as GitHub reports it.
type PullRequest struct {
	Number int
	Base   string
	// BaseSHA is the base sha GitHub holds for it: the base's tip when it was opened or its base
	// last changed, which its events carry, not the tip at each push.
	BaseSHA string
	Labels  []string
	// Title is its title, and CreatedAt when it was opened (RFC 3339, UTC).
	Title, CreatedAt string
}

// EventInputs is what the pull request event a push of the checked head starts is built from.
type EventInputs struct {
	Checked gitx.Checked
	// Repository is owner/name; Branch the head's branch.
	Repository, Branch string
	// DefaultBranch is the repository's default branch, or "" when unknown.
	DefaultBranch string
	// PullRequest is nil before one exists.
	PullRequest *PullRequest
	// Vars are the repository's variables, read when VarsRead.
	Vars     map[string]string
	VarsRead bool
	// Workspace is the execution tree; EventPath where the payload is written.
	Workspace, EventPath string
	// Changed is the count of files the change touches, base M to head H.
	Changed int
	// Title is the text the squash makes main's commit subject: the open pull request's title, or
	// the head commit's subject while none is open.
	Title string
	// RepositoryID is the repository's id on GitHub, or 0 when unread. A local head is pushed to
	// the repository itself, so it is both the head's and the base's repo id, which
	// private-names.yaml compares to tell a fork's pull request.
	RepositoryID int64
}

// Event is the pull request event a push of in.Checked's head starts, as CI's runner holds it:
// a pull request out of draft, its head H and base T, github.sha the checked merge C, its
// number and labels as GitHub reports them (number 0 and no label before one exists), and the
// action `synchronize` for a push to an open one, `opened` otherwise. A local run has no workflow
// token and no run id, so both read as empty: a step reads GitHub through the run's gh. The payload is written to in.EventPath, which
// GITHUB_EVENT_PATH names.
func Event(in EventInputs) (run.CISelection, error) {
	owner, name, ok := strings.Cut(in.Repository, "/")
	if !ok || owner == "" || name == "" {
		return run.CISelection{}, fmt.Errorf("the repository %q is not owner/name", in.Repository)
	}
	number, action, labels := 0, "opened", []any{}
	var labelNames []string
	if in.PullRequest != nil {
		number, action = in.PullRequest.Number, "synchronize"
		for _, l := range in.PullRequest.Labels {
			labels = append(labels, map[string]any{"name": l})
			labelNames = append(labelNames, l)
		}
	}
	repo := map[string]any{"full_name": in.Repository, "name": name, "owner": map[string]any{"login": owner}}
	if in.RepositoryID > 0 {
		repo["id"] = float64(in.RepositoryID)
	}
	repository := maps.Clone(repo)
	if in.DefaultBranch != "" {
		repository["default_branch"] = in.DefaultBranch
	}
	c := in.Checked
	baseSHA := c.Target
	if in.PullRequest != nil && in.PullRequest.BaseSHA != "" {
		baseSHA = in.PullRequest.BaseSHA
	}
	payload := map[string]any{
		"action": action,
		"number": float64(number),
		"pull_request": map[string]any{
			"number":        float64(number),
			"draft":         false,
			"state":         "open",
			"labels":        labels,
			"changed_files": float64(in.Changed),
			"head":          map[string]any{"sha": c.Head, "ref": in.Branch, "repo": repo},
			"base":          map[string]any{"sha": baseSHA, "ref": c.TargetRef, "repo": repo},
		},
		"repository": repository,
		// A local run before the push, which GitHub never writes: check-pr-text.sh reads what exists
		// before the push (its title, branch and commits) from it and from git.
		"quality_prepush": map[string]any{"local": true},
	}
	pull := payload["pull_request"].(map[string]any)
	pull["title"] = in.Title
	if in.PullRequest != nil && in.PullRequest.CreatedAt != "" {
		pull["created_at"] = in.PullRequest.CreatedAt
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return run.CISelection{}, err
	}
	if err := os.WriteFile(in.EventPath, raw, 0o644); err != nil {
		return run.CISelection{}, err
	}
	vars := in.Vars
	if vars == nil {
		vars = map[string]string{}
	}
	ref := "refs/pull/" + strconv.Itoa(number) + "/merge"
	return run.CISelection{
		Head: c.Head, TargetRef: c.TargetRef, Target: c.Target, MergeBase: c.MergeBase, Merge: c.Merge, TreeID: c.TreeID,
		Event: "pull_request", Action: action, PullRequest: number, Labels: labelNames,
		Contexts: run.Contexts{
			Github: map[string]any{
				"event_name": "pull_request", "event": payload, "event_path": in.EventPath,
				"sha": c.Merge, "ref": ref, "ref_name": strconv.Itoa(number) + "/merge", "ref_type": "branch",
				"head_ref": in.Branch, "base_ref": c.TargetRef,
				"repository": in.Repository, "repository_owner": owner,
				"run_attempt": "1", "run_id": "", "run_number": "", "token": "",
				"workspace": in.Workspace, "server_url": "https://github.com",
				"api_url": "https://api.github.com", "graphql_url": "https://api.github.com/graphql",
			},
			Absent: map[string]bool{
				"github.event.merge_group": true, "github.event.label": true,
				"github.event.changes": true, "github.event.review": true,
			},
			Vars: vars, VarsRead: in.VarsRead,
			Runner:    map[string]any{"os": "Linux", "arch": runnerArch(), "debug": ""},
			Workspace: in.Workspace,
		},
	}, nil
}

// runnerArch is runner.arch for this machine, in the runner's spelling.
func runnerArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "X64"
	case "arm64":
		return "ARM64"
	}
	return strings.ToUpper(runtime.GOARCH)
}

// ChangedFiles is the change's file list from base to head in repo, as GitHub's pull request
// file list reads it with renames as a deletion and an addition: what a workflow's `paths:`
// filter and the paths filter judge.
func ChangedFiles(ctx context.Context, repo, base, head string) ([]string, error) {
	out, err := gitx.Run(ctx, repo, nil, "diff", "--no-renames", "--name-only", "-z", base, head)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	slices.Sort(files)
	return files, nil
}

// SelectionRepo makes dir a bare repository that reads execRepo's objects and whose HEAD is
// head: the paths filter's git, which diffs the base it is given against HEAD, sees the branch
// head H there, never the checked merge.
func SelectionRepo(ctx context.Context, execRepo, dir, head string) error {
	if _, err := gitx.Run(ctx, filepath.Dir(dir), nil, "init", "-q", "--bare", dir); err != nil {
		return err
	}
	objects, err := gitx.Run(ctx, execRepo, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	alternates := filepath.Join(dir, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(strings.TrimSpace(string(objects))+"\n"), 0o644); err != nil {
		return err
	}
	_, err = gitx.Run(ctx, dir, nil, "update-ref", "--no-deref", "HEAD", head)
	return err
}

// PathsFilter is the command's run of a pinned dorny/paths-filter: the action's own
// dist/index.js on node, in selectRepo, whose HEAD is the branch head H, with the action's input
// defaults and the step's inputs, except that it detects the change with git from base M: CI's
// run lists the pull request's files through GitHub's API, which is the same M to H list, and a
// local run before the push has no pushed head for that API to list.
func PathsFilter(node fetch.Tool, actionDir, selectRepo, base string) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		meta, err := readAction(actionDir)
		if err != nil {
			return run.ActionEffect{}, err
		}
		if !strings.HasPrefix(meta.using, "node") {
			return run.ActionEffect{Incomplete: fmt.Sprintf("the action at %s runs %q, not a Node program", actionDir, meta.using)}, nil
		}
		inputs := maps.Clone(meta.defaults)
		maps.Copy(inputs, call.With)
		inputs["token"], inputs["base"], inputs["ref"] = "", base, ""
		if f := inputs["filters"]; f != "" && !strings.Contains(f, "\n") && !filepath.IsAbs(f) {
			inputs["filters"] = filepath.Join(call.Workspace, f)
		}
		dir, err := os.MkdirTemp(call.RunnerTemp, "_paths-filter-")
		if err != nil {
			return run.ActionEffect{}, err
		}
		output := filepath.Join(dir, "output")
		if err := os.WriteFile(output, nil, 0o644); err != nil {
			return run.ActionEffect{}, err
		}
		var env []string
		for _, kv := range call.Env {
			k, _, _ := strings.Cut(kv, "=")
			if strings.HasPrefix(k, "INPUT_") || k == "GITHUB_OUTPUT" || k == "PATH" {
				continue
			}
			env = append(env, kv)
		}
		for k, v := range inputs {
			env = append(env, "INPUT_"+strings.ToUpper(strings.ReplaceAll(k, " ", "_"))+"="+v)
		}
		env = append(env, "GITHUB_OUTPUT="+output, "PATH="+node.Bin+string(os.PathListSeparator)+func() string { v, _ := proc.EnvValue(call.Env, "PATH"); return v }())
		res, err := proc.RunCommand(ctx, proc.Command{
			ID: "dorny/paths-filter", Dir: selectRepo, Env: env, Timeout: 3 * time.Minute,
			Args: []string{filepath.Join(node.Bin, "node"), filepath.Join(actionDir, meta.main)},
		})
		if err != nil {
			return run.ActionEffect{}, err
		}
		_, sha, _ := strings.Cut(call.Uses, "@")
		tools := map[string]string{"dorny/paths-filter": sha, "node": node.Version}
		if res.Incomplete != "" {
			return run.ActionEffect{Incomplete: res.Incomplete, Tools: tools}, nil
		}
		if res.ExitCode != 0 {
			return run.ActionEffect{Failed: fmt.Sprintf("the paths filter exited %d: %s", res.ExitCode, proc.LastLines(res.Stdout+res.Stderr, 20)), Tools: tools}, nil
		}
		outputs, err := run.ReadKeyValues(output)
		if err != nil {
			return run.ActionEffect{Incomplete: "its outputs cannot be read: " + err.Error(), Tools: tools}, nil
		}
		return run.ActionEffect{Outputs: outputs, Tools: tools}, nil
	}
}

// actionMeta is what a JavaScript action's action.yml says: what runs it, its entry point and its
// inputs' defaults.
type actionMeta struct {
	using, main string
	defaults    map[string]string
}

func readAction(dir string) (actionMeta, error) {
	var file string
	for _, f := range []string{"action.yml", "action.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			file = filepath.Join(dir, f)
			break
		}
	}
	if file == "" {
		return actionMeta{}, fmt.Errorf("%s holds no action.yml", dir)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return actionMeta{}, err
	}
	var doc struct {
		Inputs map[string]struct {
			Default string `yaml:"default"`
		} `yaml:"inputs"`
		Runs struct {
			Using string `yaml:"using"`
			Main  string `yaml:"main"`
		} `yaml:"runs"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return actionMeta{}, fmt.Errorf("%s: %w", file, err)
	}
	m := actionMeta{using: doc.Runs.Using, main: doc.Runs.Main, defaults: map[string]string{}}
	for k, in := range doc.Inputs {
		if !strings.Contains(in.Default, "${{") {
			m.defaults[k] = in.Default
		}
	}
	if m.main == "" {
		return actionMeta{}, fmt.Errorf("%s names no runs.main", file)
	}
	return m, nil
}

// Repository is owner/name of a GitHub remote URL: https, ssh or scp form. A credential in the
// URL's user part is dropped before the URL is read, and a refusal never quotes the URL.
func Repository(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		if at := strings.LastIndex(rest, "@"); at >= 0 && strings.Index(rest, "/") > at {
			user := rest[:at]
			rest = rest[at+1:]
			if scheme == "ssh" && user == "git" {
				rest = "git@" + rest
			}
		}
		u = scheme + "://" + rest
	}
	m := githubRemote.FindStringSubmatch(u)
	if m == nil {
		return "", fmt.Errorf("the origin URL names no github.com repository (https, ssh or git@ form)")
	}
	return m[1] + "/" + strings.TrimSuffix(m[2], ".git"), nil
}

var githubRemote = regexp.MustCompile(`^(?:https://|ssh://git@|ssh://|git@)github\.com[:/]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)/?$`)

// ReadPullRequest is the open pull request from branch into target of repo, through gh, or nil
// when there is none; a target of "" takes the branch's one open pull request into any base. A
// read gh cannot make is an error, never an absent pull request.
func ReadPullRequest(ctx context.Context, gh, repo, branch, target string) (*PullRequest, error) {
	owner, _, _ := strings.Cut(repo, "/")
	var pulls []struct {
		Number    int    `json:"number"`
		Title     string `json:"title"`
		CreatedAt string `json:"created_at"`
		Base      struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := ghJSON(ctx, gh, fmt.Sprintf("repos/%s/pulls?head=%s&state=open&per_page=100", repo, url.QueryEscape(owner+":"+branch)), &pulls); err != nil {
		return nil, err
	}
	for _, p := range pulls {
		if target != "" && p.Base.Ref != target {
			continue
		}
		pr := &PullRequest{Number: p.Number, Base: p.Base.Ref, BaseSHA: p.Base.SHA, Title: p.Title, CreatedAt: p.CreatedAt}
		for _, l := range p.Labels {
			pr.Labels = append(pr.Labels, l.Name)
		}
		return pr, nil
	}
	return nil, nil
}

// ReadVariables is repo's Actions variables, through gh. A read gh cannot make, or one that
// holds fewer variables than the total GitHub counts, is an error.
func ReadVariables(ctx context.Context, gh, repo string) (map[string]string, error) {
	var page struct {
		Total     int `json:"total_count"`
		Variables []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"variables"`
	}
	if err := ghJSON(ctx, gh, "repos/"+repo+"/actions/variables?per_page=100", &page); err != nil {
		return nil, err
	}
	if len(page.Variables) != page.Total {
		return nil, fmt.Errorf("GitHub counts %d variables of %s and the read holds %d", page.Total, repo, len(page.Variables))
	}
	vars := map[string]string{}
	for _, v := range page.Variables {
		vars[v.Name] = v.Value
	}
	return vars, nil
}

// ReadRepositoryID is the id GitHub gives repo (owner/name).
func ReadRepositoryID(ctx context.Context, gh, repo string) (int64, error) {
	var r struct {
		ID int64 `json:"id"`
	}
	if err := ghJSON(ctx, gh, "repos/"+repo, &r); err != nil {
		return 0, err
	}
	if r.ID <= 0 {
		return 0, fmt.Errorf("gh api repos/%s names no id", repo)
	}
	return r.ID, nil
}

// ghJSON runs `gh api path` and decodes its standard output into v.
func ghJSON(ctx context.Context, gh, path string, v any) error {
	out, err := proc.Output(ctx, proc.Command{ID: "gh api " + path, Args: []string{gh, "api", path}, Timeout: time.Minute})
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("gh api %s printed no JSON of the expected shape: %w", path, err)
	}
	return nil
}
