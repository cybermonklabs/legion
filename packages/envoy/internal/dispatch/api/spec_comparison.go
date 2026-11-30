package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specpush"
)

// GET /api/v1/projects/{key}/spec/{owner}/{repo}/comparison
//
// The comparison of the spec files of one commit pushed to the spec source {owner}/{repo} of the
// project with its approved spec, as specpush.Read reads it now (R2: Dispatch "shows the answer to
// the reviewer of the change"). The commit is commit=, or the head Dispatch holds for the pull
// request pull_request= of the repository (pull_request_heads); exactly one of the two is named.
func (s *server) getSpecComparison(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.PathValue("key")
	owner, name, err := s.sourcePathRepo(r)
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	repo := owner + "/" + name
	commit, number := r.URL.Query().Get("commit"), r.URL.Query().Get("pull_request")
	if (commit == "") == (number == "") {
		writeError(w, "COMPARISON_INPUT", http.StatusBadRequest,
			"name the commit whose comparison to read (commit=<sha>) or the pull request whose head it is (pull_request=<number>), and not both")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	if number != "" {
		n, err := strconv.Atoi(number)
		if err != nil || n < 1 {
			writeError(w, "COMPARISON_INPUT", http.StatusBadRequest, fmt.Sprintf("pull_request must be the number of a pull request, got %q", number))
			return
		}
		err = pool.QueryRow(r.Context(), `select head_sha from pull_request_heads where lower(repo) = $1 and number = $2`, repo, n).Scan(&commit)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, "PULL_REQUEST_NOT_FOUND", http.StatusNotFound, fmt.Sprintf("Dispatch holds no head of pull request %s#%d", repo, n))
			return
		}
		if err != nil {
			s.writeHandlerError(w, err)
			return
		}
	}
	comparison, err := specpush.Read(r.Context(), pool, project, repo, commit)
	if errors.Is(err, specpush.ErrNoComparison) {
		writeError(w, "SPEC_COMPARISON_NOT_FOUND", http.StatusNotFound, fmt.Sprintf(
			"Dispatch holds no push of %s to %s for %s, so it has not compared its spec files: Dispatch stores them at each push of a repository that the project names a spec source", commit, repo, project))
		return
	}
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, specComparisonAnswer(comparison))
}

// specComparisonAnswer is comparison as the route answers it, each list [] where it holds nothing.
func specComparisonAnswer(comparison specpush.Comparison) model.SpecComparison {
	read := model.SpecComparison{Project: comparison.Project, Repo: comparison.Repo, Commit: comparison.Commit,
		Branch: comparison.Branch, Base: comparison.Base, Passes: comparison.Passes(),
		Unparsed: specFileProblems(comparison.Unparsed), Problems: specFileProblems(comparison.Problems),
		NotCurrent: []model.SpecNodeNotCurrent{}, Removed: append([]string{}, comparison.Removed...),
		Written: append([]string{}, comparison.Written...)}
	for _, node := range comparison.NotCurrent {
		read.NotCurrent = append(read.NotCurrent, model.SpecNodeNotCurrent{Kind: node.Kind, ID: node.ID, Held: node.Held, Current: node.Current})
	}
	return read
}

// specFileProblems is problems as a read answers them.
func specFileProblems(problems []specgraph.Problem) []model.SpecFileProblem {
	read := make([]model.SpecFileProblem, 0, len(problems))
	for _, p := range problems {
		read = append(read, model.SpecFileProblem{File: p.Pos.File, Line: p.Pos.Line, Node: p.Node, Rule: p.Rule, Detail: p.Detail})
	}
	return read
}
