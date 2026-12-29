package sidebyside

import (
	"maps"
	"slices"
)

const (
	ConnectionsTable = "github_connections"
	SealedMatch      = "sealed under a random nonce: the run opens it with the worlds' key, as the server does for the row's own connection, and " +
		"compares the token it holds, a token GitHub's fake minted at random as a generated id; a value that does not open differs from every other"
)

// SealedTokens are the columns of github_connections that hold a sealed token, each with the token's kind.
var SealedTokens = map[string]string{"access_token": "access", "refresh_token": "refresh"}

// opened answers the changes with each sealed token replaced by the token it holds.
func (c *ComparisonContext) opened(changes []ComparisonChange) []ComparisonChange {
	if !slices.ContainsFunc(changes, func(written ComparisonChange) bool { return written.Table == ConnectionsTable }) {
		return changes
	}
	changes = slices.Clone(changes)
	for k, written := range changes {
		if written.Table == ConnectionsTable {
			changes[k].Old, changes[k].New = c.openTokens(written.Old), c.openTokens(written.New)
		}
	}
	return changes
}

func (c *ComparisonContext) openTokens(row map[string]any) map[string]any {
	row = maps.Clone(row)
	of := GitHubConnection{Issuer: plain(row["issuer"]), Subject: plain(row["subject"]), UserID: plain(row["github_user_id"])}
	for column, kind := range SealedTokens {
		sealed, held := row[column].(string)
		if !held {
			continue
		}
		if token, err := OpenGitHubToken(c.gitHubTokenKey, kind, of, sealed); err == nil {
			row[column] = map[string]any{"opened": token}
		} else {
			row[column] = map[string]any{"unopened": sealed, "why": err.Error()}
		}
	}
	return row
}
