package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// oldNameAnswerLife is how long an answer of oldNameReads stands before the name is read again.
// It bounds how long a new repository created under an old name could still be taken for the
// renamed one, after the last read that found the redirect: one minute. An event under an old name
// comes from a backlog that spans a rename or from a redelivery, so the reads it costs are few. It
// is no bound on reads: events of different pull requests run at once (intakeKey), so each may
// read before the first answer is kept, and a read that fails is kept by nothing.
const oldNameAnswerLife = time.Minute

// oldNameReads answers whether a name a rename pair renames away is still the renamed repository
// on GitHub (stillRenamed), remembering each answer GitHub gave for oldNameAnswerLife. The
// intake's handlers share one, so the goroutines of different keys read its answers through one
// lock, which no GitHub read holds.
//
// Reads of one name can overlap, and neither the order they start in nor the order they finish in
// is the order in which each saw GitHub's answer for the old name. That answer moves one way only:
// once GitHub answers the name with another repository, it does not answer the renamed one again
// unless that repository is deleted. So a false, from whichever read, wins over a held true that
// stands, and a true is kept only where no false stands. Between two answers alike, the one whose
// read started later is kept, standing a minute from that read's start.
type oldNameReads struct {
	mu      sync.Mutex
	answers map[string]oldNameAnswer
	now     func() time.Time
}

// oldNameAnswer is one answer of stillRenamed and when its read started.
type oldNameAnswer struct {
	renamed bool
	at      time.Time
}

// newOldNameReads is an oldNameReads holding no answer, timed by the wall clock.
func newOldNameReads() *oldNameReads {
	return &oldNameReads{answers: map[string]oldNameAnswer{}, now: time.Now}
}

// stillRenamed reports whether GitHub answers oldName with the repository canonical is: whether a
// read of oldName answers the same repository id as a read of canonical, both made with the
// canonical repository's installation token. GitHub redirects a renamed or transferred
// repository's old name to the repository it became until a new repository is created under that
// name, and then answers the new repository ("If you do, redirects to the renamed repository will
// no longer work", GitHub's page on renaming a repository). So an event that names oldName is the
// renamed repository's while this answers true, and may be a new repository's otherwise.
//
// A read of oldName that GitHub answers 403 or 404 (githubapp.ErrRepositoryUnreadable) is an
// answer: a redirect to the canonical repository would have been readable with its token, so the
// name is another repository's, one the token cannot read. Any other failure of either read is
// returned with false and is remembered by nothing, so the next event reads again. An answer that
// names no id is such a failure (repositoryID), so two answers that name no id never compare
// equal.
//
// A read that finishes where another read's answer stands answers by the rule oldNameReads keeps:
// a standing false answers false and keeps its place, a false replaces a standing true whenever
// that true's read started, and a true keeps a standing true's place only where that read started
// later than this one.
func (r *oldNameReads) stillRenamed(ctx context.Context, client *githubapp.Client, oldName, canonical string) (bool, error) {
	key := strings.ToLower(oldName) + " " + strings.ToLower(canonical)
	r.mu.Lock()
	answer, held := r.answers[key]
	started := r.now()
	r.mu.Unlock()
	if held && started.Sub(answer.at) < oldNameAnswerLife {
		return answer.renamed, nil
	}
	renamed, err := readStillRenamed(ctx, client, oldName, canonical)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if standing, held := r.answers[key]; held && started.Sub(standing.at) < oldNameAnswerLife {
		if renamed && !standing.renamed {
			return false, nil
		}
		if renamed == standing.renamed && standing.at.After(started) {
			return renamed, nil
		}
	}
	r.answers[key] = oldNameAnswer{renamed: renamed, at: started}
	return renamed, nil
}

func readStillRenamed(ctx context.Context, client *githubapp.Client, oldName, canonical string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, canonical)
	if err != nil {
		return false, err
	}
	canonicalID, err := repositoryID(ctx, client, token, owner, repo)
	if err != nil {
		return false, err
	}
	oldOwner, oldRepo, err := refs.SplitGitHubRepo(oldName)
	if err != nil {
		return false, err
	}
	switch oldID, err := repositoryID(ctx, client, token, oldOwner, oldRepo); {
	case errors.Is(err, githubapp.ErrRepositoryUnreadable):
		return false, nil
	case err != nil:
		return false, err
	default:
		return oldID == canonicalID, nil
	}
}

// repositoryID is the id of the repository GitHub answers for owner/repo, read unconditionally
// (githubapp.Client.RepositoryIdentity), following the redirect GitHub answers a renamed
// repository's old name with. An answer that names no id is an error, never the id 0.
func repositoryID(ctx context.Context, client *githubapp.Client, token, owner, repo string) (int64, error) {
	answer, err := client.RepositoryIdentity(ctx, token, owner, repo, "")
	if err != nil {
		return 0, err
	}
	if answer.ID == 0 {
		return 0, fmt.Errorf("%s/%s: GitHub named no repository id", owner, repo)
	}
	return answer.ID, nil
}
