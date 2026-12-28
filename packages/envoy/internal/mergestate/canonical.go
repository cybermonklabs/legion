package mergestate

import "strings"

// RepositoryMoves maps a pull request under a configured former repository name to the pull
// request under the current name. The listener's subscribers implement it from the configured
// renames.
type RepositoryMoves interface {
	MovedRepository(PullRequest) (PullRequest, bool)
}

// Canonical is the identity of the one merge-state record of pull request p. GitHub matches owner
// and repository names without letter case, and a webhook, a subscription topic, the installation
// catalog and a configured rename can each spell a repository its own way. Canonical maps a former
// name that moves configures (nil configures none) to the current name, then folds the owner and
// repository to lower case, so every spelling reaches one key, one read and one notice. A topic
// record (TopicOnly) keeps its subscription's spelling: it names the topic, not the repository.
//
// Every writer that creates a pull request's record from a name it was given calls Canonical
// first. A record an earlier release kept under another letter case does not move: the listener's
// start and scans owe and scan the canonical record in its place (joined), so the earlier record
// is owed no read and its interest lapses.
func Canonical(p PullRequest, moves RepositoryMoves) PullRequest {
	if p.TopicOnly {
		return p
	}
	if moves != nil {
		if current, ok := moves.MovedRepository(p); ok {
			p.Owner, p.Repo = current.Owner, current.Repo
		}
	}
	p.Owner, p.Repo = strings.ToLower(p.Owner), strings.ToLower(p.Repo)
	return p
}

// joined is the record the listener's start and scans owe and scan for a record of pull request
// r: the canonical record of r when r names it in another letter case, as a record an earlier
// release kept does, and r otherwise. A record under a former name is its own: a rename moves it
// (prepareMoves).
func (l *Listener) joined(r PullRequest) PullRequest {
	if p := l.canonical(r); repositoryIdentity(p) == repositoryIdentity(r) {
		return p
	}
	return r
}

// canonical is Canonical under the renames the listener's subscribers configure.
func (l *Listener) canonical(p PullRequest) PullRequest {
	moves, _ := l.Subscribers.(RepositoryMoves)
	return Canonical(p, moves)
}
