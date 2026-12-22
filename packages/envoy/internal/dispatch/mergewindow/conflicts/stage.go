package conflicts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

type StageMember struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Below  string `json:"below"`
}

// StageRequest builds a staging chain of Members on Base and, with Push, pushes it to Ref. The
// worker fetches and pushes with Token, through Proxy where it is set.
type StageRequest struct {
	Repo      string        `json:"repo"`
	Token     string        `json:"token"`
	Base      string        `json:"base"`
	Members   []StageMember `json:"members"`
	Push      bool          `json:"push"`
	Ref       string        `json:"ref"`
	ExpectSHA string        `json:"expect_sha"`
	Proxy     *Proxy        `json:"proxy,omitempty"`
}

func (r StageRequest) secrets() []string { return r.remote().secrets() }

func (r StageRequest) remote() remote { return remote{token: r.Token, proxy: r.Proxy} }

type StageConflict struct {
	Number    int      `json:"number"`
	Files     []string `json:"files"`
	FileCount int      `json:"file_count"`
}

type StageAnswer struct {
	Commits  []string       `json:"commits"`
	SHA      string         `json:"sha"`
	Tree     string         `json:"tree"`
	Conflict *StageConflict `json:"conflict"`
	Changed  bool           `json:"staging_changed"`
	Pushed   bool           `json:"pushed"`
	Method   int            `json:"method"`
}

// DeleteRefsRequest deletes Refs from the origin with Token, through Proxy where it is set.
type DeleteRefsRequest struct {
	Repo  string   `json:"repo"`
	Token string   `json:"token"`
	Refs  []string `json:"refs"`
	Proxy *Proxy   `json:"proxy,omitempty"`
}

func (r DeleteRefsRequest) secrets() []string { return r.remote().secrets() }

func (r DeleteRefsRequest) remote() remote { return remote{token: r.Token, proxy: r.Proxy} }

// StaleStackError refuses an upper member whose head does not contain its lower layer's head.
// Repeating a build of the same heads cannot resolve this refusal.
type StaleStackError struct {
	Number int
}

func (e *StaleStackError) Error() string {
	return fmt.Sprintf("%s pull request #%d does not contain its lower layer's head", StackNotUpToDatePrefix, e.Number)
}

const staleStackCode = "stale_stack"

type stagingRefusal struct {
	Code   string `json:"code"`
	Number int    `json:"number"`
}

var stagingRefRule = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

func parseStagingRef(ref string) (string, error) {
	if !stagingRefRule.MatchString(ref) {
		return "", fmt.Errorf("ref must be automation/merge-bot/<lowercase UUIDv7>/<positive push number>")
	}
	return ref, nil
}

func parseStage(req StageRequest) (StageRequest, error) {
	if len(req.Members) == 0 || len(req.Members) > maxQuestions {
		return StageRequest{}, fmt.Errorf("a staging request carries 1 to %d members", maxQuestions)
	}
	var err error
	if req.Repo, err = parseRepo(req.Repo); err != nil {
		return StageRequest{}, err
	}
	if req.Base, err = parseCommit("base", req.Base); err != nil {
		return StageRequest{}, err
	}
	if req.Proxy, err = parseProxy(req.Proxy); err != nil {
		return StageRequest{}, err
	}
	for i := range req.Members {
		member := &req.Members[i]
		if member.Number < 1 {
			return StageRequest{}, fmt.Errorf("members[%d].number must be positive", i)
		}
		if member.Head, err = parseCommit(fmt.Sprintf("members[%d].head", i), member.Head); err != nil {
			return StageRequest{}, err
		}
		if member.Below != "" {
			if member.Below, err = parseCommit(fmt.Sprintf("members[%d].below", i), member.Below); err != nil {
				return StageRequest{}, err
			}
		}
	}
	if req.Push {
		if req.Ref, err = parseStagingRef(req.Ref); err != nil {
			return StageRequest{}, err
		}
		if req.ExpectSHA, err = parseCommit("expect_sha", req.ExpectSHA); err != nil {
			return StageRequest{}, err
		}
	}
	return req, nil
}

func (h *handler) stage(w http.ResponseWriter, request *http.Request) {
	var raw StageRequest
	if !decode(w, request, &raw) {
		return
	}
	req, err := parseStage(raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.acquire(request.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer h.release()
	repo, err := h.repository(req.Repo)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	answer, err := repo.stage(request.Context(), req)
	if err != nil {
		var stale *StaleStackError
		if errors.As(err, &stale) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			respond(w, stagingRefusal{Code: staleStackCode, Number: stale.Number})
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respond(w, answer)
}

func (r *repository) stage(ctx context.Context, req StageRequest) (StageAnswer, error) {
	shas := make([]string, 0, 1+2*len(req.Members))
	shas = append(shas, req.Base)
	for _, member := range req.Members {
		shas = append(shas, member.Head)
		if member.Below != "" {
			shas = append(shas, member.Below)
		}
	}
	if err := r.prepareAll(ctx, req.remote(), [][]string{shas})[0]; err != nil {
		return StageAnswer{}, err
	}
	defer r.worked(ctx)
	r.objects.RLock()
	defer r.objects.RUnlock()
	dir, err := r.borrowComparison(ctx)
	if err != nil {
		return StageAnswer{}, err
	}
	defer r.returnComparison(dir)
	g := &gitRunner{repo: r, dir: dir, via: req.remote(), shared: true}
	answer := StageAnswer{Method: MethodVersion, Commits: make([]string, 0, len(req.Members))}
	tip := req.Base
	for _, member := range req.Members {
		var options []string
		if member.Below != "" {
			ancestor, err := g.isAncestor(ctx, member.Below, member.Head)
			if err != nil {
				return StageAnswer{}, err
			}
			if !ancestor {
				return StageAnswer{}, &StaleStackError{Number: member.Number}
			}
			options = []string{"--merge-base=" + member.Below}
		}
		merged, err := g.merge(ctx, options, "change", tip, "priority", member.Head)
		if err != nil {
			return StageAnswer{}, err
		}
		if merged.conflicted {
			files, count := capFiles(normalNames(merged.paths))
			answer.Conflict = &StageConflict{Number: member.Number, Files: files, FileCount: count}
			return answer, nil
		}
		message := fmt.Sprintf("merge bot staging: %s (#%d)\n", member.Head[:12], member.Number)
		tip, err = g.squashMessage(ctx, tip, merged.tree, message)
		if err != nil {
			return StageAnswer{}, err
		}
		answer.Commits = append(answer.Commits, tip)
		answer.Tree = merged.tree
	}
	answer.SHA = tip
	if req.Push {
		if tip != req.ExpectSHA {
			answer.Changed = true
			return answer, nil
		}
		ref := "refs/heads/" + req.Ref
		// The empty lease permits creation, never a fast-forward of an existing ref.
		if _, err := g.run(ctx, nil, "push", "--force-with-lease="+ref+":", "--", "origin", tip+":"+ref); err != nil {
			refs, readErr := g.remoteStagingRefs(ctx, []string{ref})
			if readErr != nil || refs[ref] != tip {
				return StageAnswer{}, fmt.Errorf("push staging ref %s: %w", req.Ref, err)
			}
		}
		answer.Pushed = true
	}
	return answer, nil
}

func (h *handler) deleteStagingRefs(w http.ResponseWriter, request *http.Request) {
	var req DeleteRefsRequest
	if !decode(w, request, &req) {
		return
	}
	var err error
	if req.Repo, err = parseRepo(req.Repo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Refs) > maxQuestions {
		http.Error(w, fmt.Sprintf("a delete request carries at most %d refs", maxQuestions), http.StatusBadRequest)
		return
	}
	if req.Proxy, err = parseProxy(req.Proxy); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for i, ref := range req.Refs {
		if req.Refs[i], err = parseStagingRef(ref); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if len(req.Refs) == 0 {
		respond(w, struct{}{})
		return
	}
	if err := h.acquire(request.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer h.release()
	repo, err := h.repository(req.Repo)
	if err == nil {
		err = repo.deleteStagingRefs(request.Context(), req)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respond(w, struct{}{})
}

// deleteStagingRefs deletes each of req's refs the origin holds. It reads them first, which needs
// no clone, and the push that deletes them runs in the clone, made where it has none in the object
// format of the ids the origin answered (createFor): a push names its refs in its repository's
// format, and a request to delete names no commit.
func (r *repository) deleteStagingRefs(ctx context.Context, req DeleteRefsRequest) error {
	if err := r.makeDirs(); err != nil {
		return err
	}
	read := &gitRunner{repo: r, dir: r.home, via: req.remote()}
	names := make([]string, len(req.Refs))
	for i, ref := range req.Refs {
		names[i] = "refs/heads/" + ref
	}
	refs, err := read.remoteStagingRefs(ctx, names)
	if err != nil {
		return err
	}
	args := []string{"push", "--", "origin"}
	commit := ""
	for _, ref := range names {
		if sha := refs[ref]; sha != "" {
			args = append(args, ":"+ref)
			commit = cmp.Or(commit, sha)
		}
	}
	if len(args) == 3 {
		return nil
	}
	if err := r.createFor(ctx, commit); err != nil {
		return err
	}
	r.objects.RLock()
	defer r.objects.RUnlock()
	g := &gitRunner{repo: r, dir: r.dir, via: req.remote()}
	if _, err := g.run(ctx, nil, args...); err != nil {
		// Another worker may have completed the same delete while this request was in flight.
		remaining, readErr := read.remoteStagingRefs(ctx, names)
		if readErr != nil || len(remaining) != 0 {
			return err
		}
	}
	return nil
}

func (g *gitRunner) remoteStagingRefs(ctx context.Context, names []string) (map[string]string, error) {
	out, err := g.run(ctx, nil, append([]string{"ls-remote", "--refs", "--", "origin"}, names...)...)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]string)
	for line := range strings.Lines(string(out)) {
		sha, ref, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if !ok || !shaRule.MatchString(sha) {
			return nil, fmt.Errorf("git ls-remote returned an unread staging ref")
		}
		for _, name := range names {
			if ref == name {
				refs[ref] = sha
				break
			}
		}
	}
	return refs, nil
}
