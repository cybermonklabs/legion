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

// admitOldName holds an event that names given as its pull request's repository to GitHub's
// answer for that name, before handlePullRequestEnvelope writes anything of the event: the forget
// of a merged pull request's delivery inputs, the head row (recordPullRequestHead) and the merge
// handling. An event that names canonical itself is admitted with no read. One that names a rename
// pair's old name is admitted only while GitHub still answers that name with the canonical
// repository (oldNameReads.stillRenamed): a new repository created under the old name ends
// GitHub's redirect and sends both of its names under the old name, as an event the renamed
// repository sent before its rename does, so the names alone cannot tell the two apart.
//
// Where GitHub answers the old name with another repository, the answer is
// errOldNameIsAnotherRepository. Where GitHub's answer cannot be read, it is errOldNameUnread,
// marked as a head row not stored (markHeadNotStored), so the envelope is handed back and read
// again: a failed read is no licence to write over the canonical repository's rows. A rate limit,
// which this tests on the read's own error (githubapp.AsRateLimit), is returned unmarked: handing
// the envelope back would spend the limit over again, and the pull request's next event reads the
// old name again.
func (in *Intake) admitOldName(ctx context.Context, given, canonical string) error {
	if strings.EqualFold(given, canonical) {
		return nil
	}
	renamed, err := in.oldNames.stillRenamed(ctx, in.github, given, canonical)
	if err != nil {
		unread := fmt.Errorf("%w: read whether GitHub still answers %s with %s: %w", errOldNameUnread, given, canonical, err)
		if _, limited := githubapp.AsRateLimit(err); limited {
			return unread
		}
		return markHeadNotStored(unread)
	}
	if !renamed {
		return fmt.Errorf("%w: GitHub answers %s with a repository other than %s", errOldNameIsAnotherRepository, given, canonical)
	}
	return nil
}

// errOldNameIsAnotherRepository is admitOldName's answer for an event that names a renamed
// repository's old name when GitHub answers that name with another repository: a new repository
// took the name, and its event is stored as nothing of the renamed repository's.
// handlePullRequestEnvelope acknowledges such an event, having written nothing.
var errOldNameIsAnotherRepository = errors.New("the event names a renamed repository's old name, which GitHub answers with another repository")

// errOldNameUnread is admitOldName's answer for an event that names a renamed repository's old
// name when GitHub's answer for that name could not be read. Nothing is written.
var errOldNameUnread = errors.New("the event names a renamed repository's old name, and GitHub's answer for that name was not read")
