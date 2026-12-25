package githubfake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	pullOpen   = "open"
	pullClosed = "closed"
	pullMerged = "merged"
)

const historyBodyLimit = 1 << 28

const (
	compareUnpaged     = 250
	comparePerPage     = 250
	comparePerPageMost = 1000
)

type historyModel struct {
	name          string
	defaultBranch string
	ancestry      *Ancestry
	branches      map[string]string
	pulls         map[int]*historyPull
	pullsOf       map[string][]int
}

type historyPull struct {
	number      int
	title       string
	author      string
	headRef     string
	baseRef     string
	commits     []int32
	state       string
	mergeCommit string
	mergedAt    time.Time
	mergedBy    string
	labels      []string
}

func newHistoryModel(told RepositoryHistory) (*historyModel, error) {
	if _, err := ownerOf(told.Repository); err != nil {
		return nil, err
	}
	if told.DefaultBranch == "" {
		return nil, fmt.Errorf("githubfake: the history of %s names no default branch", told.Repository)
	}
	h := &historyModel{
		name: told.Repository, defaultBranch: told.DefaultBranch, ancestry: newAncestry(len(told.Commits)),
		branches: make(map[string]string, len(told.Branches)), pulls: make(map[int]*historyPull, len(told.Pulls)),
		pullsOf: map[string][]int{},
	}
	for _, commit := range told.Commits {
		if err := h.ancestry.add(commit.SHA, commit.Parents, commit.Message, commit.At); err != nil {
			return nil, fmt.Errorf("githubfake: the history of %s: %w", told.Repository, err)
		}
	}
	for branch, tip := range told.Branches {
		if _, held := h.ancestry.bySHA[tip]; branch == "" || !held {
			return nil, fmt.Errorf("githubfake: the history of %s puts the branch %q at %s, which it does not hold", told.Repository, branch, tip)
		}
		h.branches[branch] = tip
	}
	if _, held := h.branches[h.defaultBranch]; !held {
		return nil, fmt.Errorf("githubfake: the history of %s puts its default branch %s at no commit", told.Repository, h.defaultBranch)
	}
	for _, listed := range told.Pulls {
		pull, err := h.newPull(listed)
		if err != nil {
			return nil, err
		}
		h.pulls[pull.number] = pull
		for _, commit := range pull.commits {
			h.index(h.ancestry.commits[commit].sha, pull.number)
		}
		if pull.state == pullMerged {
			h.index(pull.mergeCommit, pull.number)
		}
	}
	return h, nil
}

func (h *historyModel) newPull(told Pull) (*historyPull, error) {
	switch {
	case told.Number < 1:
		return nil, fmt.Errorf("githubfake: the history of %s holds the pull request %d", h.name, told.Number)
	case h.pulls[told.Number] != nil:
		return nil, fmt.Errorf("githubfake: the history of %s holds the pull request #%d twice", h.name, told.Number)
	case len(told.Commits) == 0:
		return nil, fmt.Errorf("githubfake: the pull request #%d of %s holds no commit", told.Number, h.name)
	case told.State != pullOpen && told.State != pullClosed && told.State != pullMerged:
		return nil, fmt.Errorf("githubfake: the pull request #%d of %s is %q, not open, closed or merged", told.Number, h.name, told.State)
	}
	pull := &historyPull{
		number: told.Number, title: told.Title, author: told.Author, headRef: told.HeadRef, baseRef: told.BaseRef,
		commits: make([]int32, len(told.Commits)), state: told.State, mergeCommit: told.MergeCommit, mergedAt: told.MergedAt,
	}
	for i, sha := range told.Commits {
		at, held := h.ancestry.bySHA[sha]
		if !held {
			return nil, fmt.Errorf("githubfake: the pull request #%d of %s holds the commit %s, which the history does not", told.Number, h.name, sha)
		}
		pull.commits[i] = at
	}
	if told.State == pullMerged {
		if _, held := h.ancestry.bySHA[told.MergeCommit]; !held || told.MergedAt.IsZero() {
			return nil, fmt.Errorf("githubfake: the merged pull request #%d of %s names no merge time or no merge commit the history holds (%q)", told.Number, h.name, told.MergeCommit)
		}
	}
	return pull, nil
}

func (h *historyModel) index(sha string, number int) {
	numbers := h.pullsOf[sha]
	if at, held := slices.BinarySearch(numbers, number); !held {
		h.pullsOf[sha] = slices.Insert(numbers, at, number)
	}
}

func (h *historyModel) unindex(sha string, number int) {
	numbers := h.pullsOf[sha]
	if at, held := slices.BinarySearch(numbers, number); held {
		h.pullsOf[sha] = slices.Delete(numbers, at, at+1)
	}
}

func (h *historyModel) resolve(ref string) (int32, bool) {
	if at, held := h.ancestry.bySHA[ref]; held {
		return at, true
	}
	if tip, held := h.branches[ref]; held {
		return h.ancestry.bySHA[tip], true
	}
	return 0, false
}

func (h *historyModel) head(pull *historyPull) *historyCommit {
	return &h.ancestry.commits[pull.commits[len(pull.commits)-1]]
}

func (h *historyModel) merged(pull *historyPull) merged {
	return merged{at: pull.mergedAt, commit: pull.mergeCommit, author: pull.author, labels: slices.Clone(pull.labels)}
}

func (h *historyModel) merge(told Merge) (moved string, err error) {
	pull := h.pulls[told.Number]
	if pull == nil {
		return "", fmt.Errorf("githubfake: the history of %s holds no pull request #%d", h.name, told.Number)
	}
	base := cmp.Or(pull.baseRef, h.defaultBranch)
	tip, held := h.branches[base]
	if pull.state != pullMerged && !held {
		return "", fmt.Errorf("githubfake: the history of %s puts %s, the base of #%d, at no commit", h.name, base, told.Number)
	}
	pull.author, pull.labels, pull.mergedAt, pull.mergedBy = told.Author, slices.Clone(told.Labels), told.MergedAt, told.Author
	if pull.state == pullMerged {
		return "", nil
	}
	commit := cmp.Or(pull.mergeCommit, MergeCommitSHA(told.Repository, told.Number))
	if _, held := h.ancestry.bySHA[commit]; !held {
		if err := h.ancestry.add(commit, []string{tip, h.head(pull).sha}, h.mergeMessage(pull), told.MergedAt); err != nil {
			return "", err
		}
	}
	pull.state, pull.mergeCommit = pullMerged, commit
	h.index(commit, told.Number)
	h.branches[base] = commit
	return base, nil
}

func (h *historyModel) mergeMessage(pull *historyPull) string {
	owner, _ := ownerOf(h.name)
	number := strconv.Itoa(pull.number)
	return "Merge pull request #" + number + " from " + owner + "/" + cmp.Or(pull.headRef, "head-"+number) + "\n\n" + pull.title
}

func (h *historyModel) mergeGroup(told MergeGroup) (MergeGroupCommit, error) {
	pull := h.pulls[told.Number]
	if pull == nil {
		return MergeGroupCommit{}, fmt.Errorf("githubfake: the history of %s holds no pull request #%d", h.name, told.Number)
	}
	if base := cmp.Or(pull.baseRef, h.defaultBranch); told.Base != base {
		return MergeGroupCommit{}, fmt.Errorf("githubfake: a merge group of %s queues #%d on %q, not on its base %s", h.name, told.Number, told.Base, base)
	}
	tip, held := h.branches[told.Base]
	if !held {
		return MergeGroupCommit{}, fmt.Errorf("githubfake: the history of %s puts %s, the base of #%d, at no commit", h.name, told.Base, told.Number)
	}
	head := h.head(pull).sha
	commit := shaOf(h.name + "#" + strconv.Itoa(told.Number) + "@queue " + tip + "+" + head)
	if _, held := h.ancestry.bySHA[commit]; !held {
		if err := h.ancestry.add(commit, []string{tip, head}, h.mergeMessage(pull), time.Now().UTC().Truncate(time.Second)); err != nil {
			return MergeGroupCommit{}, err
		}
	}
	branch := "gh-readonly-queue/" + told.Base + "/pr-" + strconv.Itoa(told.Number) + "-" + tip
	h.branches[branch] = commit
	return MergeGroupCommit{HeadSHA: commit, HeadRef: "refs/heads/" + branch, BaseSHA: tip, BaseRef: "refs/heads/" + told.Base}, nil
}

func (h *historyModel) move(told Move) error {
	if told.Branch == "" {
		return fmt.Errorf("githubfake: a move of %s names no branch", h.name)
	}
	if _, held := h.ancestry.bySHA[told.Tip]; !held {
		return fmt.Errorf("githubfake: a move of %s puts %s at %q, which its history does not hold", h.name, told.Branch, told.Tip)
	}
	if told.Merge != nil {
		pull := h.pulls[told.Merge.Number]
		switch {
		case pull == nil:
			return fmt.Errorf("githubfake: a move of %s merges #%d, which its history does not hold", h.name, told.Merge.Number)
		case cmp.Or(pull.baseRef, h.defaultBranch) != told.Branch:
			return fmt.Errorf("githubfake: a move of %s merges #%d into %s, not its base %s", h.name, told.Merge.Number, told.Branch, cmp.Or(pull.baseRef, h.defaultBranch))
		case told.Merge.Author == "" || told.Merge.At.IsZero():
			return fmt.Errorf("githubfake: a move of %s merges #%d with no author or no time", h.name, told.Merge.Number)
		}
		if pull.state == pullMerged {
			h.unindex(pull.mergeCommit, pull.number)
		}
		pull.state, pull.mergeCommit, pull.mergedAt, pull.mergedBy = pullMerged, told.Tip, told.Merge.At, told.Merge.Author
		h.index(told.Tip, pull.number)
	}
	h.branches[told.Branch] = told.Tip
	return nil
}

func (h *historyModel) signature(commit *historyCommit) map[string]any {
	return map[string]any{"name": appSlug, "email": appSlug + "@example.invalid", "date": cmp.Or(commit.at, recorded)}
}

func (h *historyModel) parents(commit *historyCommit) []map[string]string {
	parents := make([]map[string]string, len(commit.parents))
	for i, parent := range commit.parents {
		parents[i] = map[string]string{"sha": h.ancestry.commits[parent].sha}
	}
	return parents
}

func (h *historyModel) restCommit(full string, at int32) map[string]any {
	commit := &h.ancestry.commits[at]
	signature := h.signature(commit)
	return map[string]any{
		"sha": commit.sha,
		"commit": map[string]any{
			"author": signature, "committer": signature, "message": commit.message,
			"tree": map[string]string{"sha": shaOf(full + ":" + commit.sha)},
		},
		"parents": h.parents(commit),
	}
}

func (h *historyModel) gitCommit(full string, at int32) map[string]any {
	commit := &h.ancestry.commits[at]
	signature := h.signature(commit)
	return map[string]any{
		"sha": commit.sha, "tree": map[string]string{"sha": shaOf(full + ":" + commit.sha)}, "message": commit.message,
		"parents": h.parents(commit), "author": signature, "committer": signature,
	}
}

func (h *historyModel) pullPayload(full string, pull *historyPull) map[string]any {
	number := strconv.Itoa(pull.number)
	head := h.head(pull)
	created := cmp.Or(h.ancestry.commits[pull.commits[0]].at, recorded)
	updated := cmp.Or(head.at, recorded)
	state, mergedAt, mergeCommit, mergedBy, closedAt := pullOpen, any(nil), any(nil), any(nil), any(nil)
	switch pull.state {
	case pullMerged:
		state, mergedAt, mergeCommit, updated, closedAt = pullClosed, pull.mergedAt, pull.mergeCommit, pull.mergedAt, pull.mergedAt
		if pull.mergedBy != "" {
			mergedBy = map[string]string{"login": pull.mergedBy}
		}
	case pullClosed:
		state, closedAt = pullClosed, updated
	}
	labels := []any{}
	for _, name := range pull.labels {
		labels = append(labels, map[string]string{"name": name})
	}
	return map[string]any{
		"number": pull.number, "state": state, "title": cmp.Or(pull.title, "Pull request "+number), "body": "",
		"html_url": "https://github.com/" + full + "/pull/" + number, "user": map[string]string{"login": cmp.Or(pull.author, appSlug)},
		"labels": labels, "merged": pull.state == pullMerged, "merged_at": mergedAt, "merge_commit_sha": mergeCommit,
		"merged_by": mergedBy, "closed_at": closedAt, "locked": false, "created_at": created, "updated_at": updated,
		"additions": 0, "deletions": 0, "changed_files": 0, "commits": len(pull.commits),
		"head": map[string]any{"ref": cmp.Or(pull.headRef, "head-"+number), "sha": head.sha, "repo": map[string]string{"full_name": full}},
		"base": map[string]any{"ref": cmp.Or(pull.baseRef, h.defaultBranch), "repo": map[string]any{"full_name": full, "archived": false}},
	}
}

func (f *Fake) readHistory(full string, read func(h *historyModel) (answer, bool)) (answer, bool) {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	h := f.histories[strings.ToLower(full)]
	if h == nil {
		return answer{}, false
	}
	return read(h)
}

func (f *Fake) defaultBranchOf(full string) string {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	if h := f.histories[strings.ToLower(full)]; h != nil {
		return h.defaultBranch
	}
	return defaultBranch
}

func (f *Fake) parentsOf(full, sha string) []string {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	h := f.histories[strings.ToLower(full)]
	if h == nil {
		return nil
	}
	at, held := h.ancestry.bySHA[sha]
	if !held {
		return nil
	}
	parents := h.ancestry.commits[at].parents
	shas := make([]string, len(parents))
	for i, parent := range parents {
		shas[i] = h.ancestry.commits[parent].sha
	}
	return shas
}

func (f *Fake) takeHistory(r *http.Request) answer {
	if r.Method != http.MethodPost {
		return methodNotAllowed(http.MethodPost)
	}
	var told History
	decoder := json.NewDecoder(io.LimitReader(r.Body, historyBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a history's body is no History: " + err.Error()})
	}
	if len(told.Repositories) == 0 {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: the history names no repository"})
	}
	models := make(map[string]*historyModel, len(told.Repositories))
	for _, repository := range told.Repositories {
		key := strings.ToLower(repository.Repository)
		if models[key] != nil {
			return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: the history names " + repository.Repository + " twice"})
		}
		model, err := newHistoryModel(repository)
		if err != nil {
			return jsonAnswer(http.StatusBadRequest, map[string]string{"message": err.Error()})
		}
		models[key] = model
	}
	f.headsMu.Lock()
	for key, model := range models {
		f.histories[key] = model
	}
	f.headsMu.Unlock()
	for _, repository := range told.Repositories {
		_, _ = fmt.Fprintf(f.log, "githubfake: %s answers from the history it was told: %d commits, %d branches, %d pull requests\n",
			repository.Repository, len(repository.Commits), len(repository.Branches), len(repository.Pulls))
	}
	return noContent()
}

func (f *Fake) takeMove(r *http.Request) answer {
	switch r.Method {
	case http.MethodGet:
		f.headsMu.RLock()
		defer f.headsMu.RUnlock()
		return jsonAnswer(http.StatusOK, append([]MoveRecord{}, f.moves...))
	case http.MethodPost:
	default:
		return methodNotAllowed(http.MethodGet, http.MethodPost)
	}
	var told Move
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a move's body is no Move: " + err.Error()})
	}
	f.headsMu.Lock()
	h := f.histories[strings.ToLower(told.Repository)]
	var err error
	if h == nil {
		err = fmt.Errorf("githubfake: a move of %q names no repository the fake was told a history of", told.Repository)
	} else {
		err = h.move(told)
	}
	if err == nil {
		record := MoveRecord{Repository: h.name, Branch: told.Branch, Tip: told.Tip, At: time.Now().UTC()}
		if told.Merge != nil {
			record.Merge = told.Merge.Number
		}
		f.moves = append(f.moves, record)
	}
	f.headsMu.Unlock()
	if err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": err.Error()})
	}
	_, _ = fmt.Fprintf(f.log, "githubfake: %s moved %s to %s\n", told.Repository, told.Branch, told.Tip)
	return noContent()
}

func (f *Fake) takeMergeGroup(r *http.Request) answer {
	if r.Method != http.MethodPost {
		return methodNotAllowed(http.MethodPost)
	}
	var told MergeGroup
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a merge group's body is no MergeGroup: " + err.Error()})
	}
	f.headsMu.Lock()
	h := f.histories[strings.ToLower(told.Repository)]
	var made MergeGroupCommit
	var err error
	if h == nil {
		err = fmt.Errorf("githubfake: a merge group of %q names no repository the fake was told a history of", told.Repository)
	} else {
		made, err = h.mergeGroup(told)
	}
	f.headsMu.Unlock()
	if err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": err.Error()})
	}
	_, _ = fmt.Fprintf(f.log, "githubfake: %s queued #%d on %s at %s as %s\n", told.Repository, told.Number, told.Base, made.BaseSHA, made.HeadSHA)
	return jsonAnswer(http.StatusOK, made)
}

func (c *call) toldRepository() (answer, bool) {
	full := c.repository()
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		payload := repositoryPayload(full)
		payload["default_branch"] = h.defaultBranch
		return jsonAnswer(http.StatusOK, payload), true
	})
}

func (h *historyModel) lacksRef(ref string) bool {
	_, held := h.resolve(ref)
	return !held && !wholeSHA.MatchString(ref)
}

func gitHubRefusal(status int, message, documentation string) answer {
	return jsonAnswer(status, map[string]string{
		"message": message, "documentation_url": "https://docs.github.com/rest/" + documentation, "status": strconv.Itoa(status),
	})
}

func (c *call) toldCommit() (answer, bool) {
	full := c.repository()
	ref := c.params["ref"]
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		at, held := h.resolve(ref)
		switch {
		case held && strings.Contains(c.request.Header.Get("Accept"), "vnd.github.sha"):
			return answer{status: http.StatusOK, body: []byte(h.ancestry.commits[at].sha), header: http.Header{"Content-Type": {"application/vnd.github.sha; charset=utf-8"}}}, true
		case held:
			return jsonAnswer(http.StatusOK, h.restCommit(full, at)), true
		case h.lacksRef(ref):
			return gitHubRefusal(http.StatusUnprocessableEntity, "No commit found for SHA: "+ref, "commits/commits#get-a-commit"), true
		}
		return answer{}, false
	})
}

func (c *call) toldGitCommit() (answer, bool) {
	full := c.repository()
	sha := c.params["sha"]
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		if at, held := h.ancestry.bySHA[sha]; held {
			return jsonAnswer(http.StatusOK, h.gitCommit(full, at)), true
		}
		if !wholeSHA.MatchString(sha) {
			return gitHubRefusal(http.StatusNotFound, "Not Found", "git/commits#get-a-commit-object"), true
		}
		return answer{}, false
	})
}

func (c *call) toldBranch() (answer, bool) {
	return c.fake.readHistory(c.repository(), func(h *historyModel) (answer, bool) {
		tip, held := h.branches[c.params["branch"]]
		if !held {
			return gitHubRefusal(http.StatusNotFound, "Not Found", "git/refs#get-a-reference"), true
		}
		return jsonAnswer(http.StatusOK, map[string]any{
			"ref": "refs/heads/" + c.params["branch"], "object": map[string]string{"sha": tip, "type": "commit"},
		}), true
	})
}

func (c *call) toldComparison() (answer, bool) {
	full := c.repository()
	base, head, ok := strings.Cut(c.params["basehead"], "...")
	if !ok {
		return answer{}, false
	}
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		if h.lacksRef(base) || h.lacksRef(head) {
			return gitHubRefusal(http.StatusNotFound, "Not Found", "commits/commits#compare-two-commits"), true
		}
		from, held := h.resolve(base)
		to, alsoHeld := h.resolve(head)
		if !held || !alsoHeld {
			return answer{}, false
		}
		found := h.ancestry.compare(from, to)
		if found.mergeBase < 0 {
			return jsonAnswer(http.StatusNotFound, map[string]string{"message": "No common ancestor between " + base + " and " + head + "."}), true
		}
		status := "identical"
		switch {
		case len(found.ahead) > 0 && found.behind > 0:
			status = "diverged"
		case len(found.ahead) > 0:
			status = "ahead"
		case found.behind > 0:
			status = "behind"
		}
		first, last, link := comparisonPage(c.request, len(found.ahead))
		commits := make([]any, 0, last-first)
		for _, at := range found.ahead[first:last] {
			commits = append(commits, h.restCommit(full, at))
		}
		return withLink(jsonAnswer(http.StatusOK, map[string]any{
			"status": status, "ahead_by": len(found.ahead), "behind_by": found.behind, "total_commits": len(found.ahead),
			"base_commit": h.restCommit(full, from), "merge_base_commit": h.restCommit(full, found.mergeBase),
			"commits": commits, "files": []any{},
		}), link), true
	})
}

func (c *call) toldPull() (answer, bool) {
	full := c.repository()
	number, err := strconv.Atoi(c.params["number"])
	if err != nil {
		return answer{}, false
	}
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		pull := h.pulls[number]
		if pull == nil {
			return answer{}, false
		}
		return jsonAnswer(http.StatusOK, h.pullPayload(full, pull)), true
	})
}

func (c *call) toldPullCommits() (answer, bool) {
	full := c.repository()
	number, err := strconv.Atoi(c.params["number"])
	if err != nil {
		return answer{}, false
	}
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		pull := h.pulls[number]
		if pull == nil {
			return answer{}, false
		}
		first, last, link := paginate(c.request, len(pull.commits))
		list := make([]any, 0, last-first)
		for _, at := range pull.commits[first:last] {
			list = append(list, h.restCommit(full, at))
		}
		return withLink(jsonAnswer(http.StatusOK, list), link), true
	})
}

func (c *call) toldCommitPulls() (answer, bool) {
	full := c.repository()
	ref := c.params["sha"]
	return c.fake.readHistory(full, func(h *historyModel) (answer, bool) {
		if h.lacksRef(ref) {
			return gitHubRefusal(http.StatusUnprocessableEntity, "No commit found for SHA: "+ref, "commits/commits#list-pull-requests-associated-with-a-commit"), true
		}
		var numbers []int
		if at, held := h.resolve(ref); held {
			numbers = h.pullsOf[h.ancestry.commits[at].sha]
		}
		first, last, link := paginate(c.request, len(numbers))
		list := make([]any, 0, last-first)
		for _, number := range numbers[first:last] {
			list = append(list, h.pullPayload(full, h.pulls[number]))
		}
		return withLink(jsonAnswer(http.StatusOK, list), link), true
	})
}

func comparisonPage(r *http.Request, total int) (first, last int, link string) {
	query := r.URL.Query()
	if !query.Has("per_page") && !query.Has("page") {
		return max(total-compareUnpaged, 0), total, ""
	}
	return paginateBy(r, total, comparePerPage, comparePerPageMost)
}
