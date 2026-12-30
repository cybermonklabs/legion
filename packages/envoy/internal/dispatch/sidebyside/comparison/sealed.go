package comparison

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const connectionsTable = "github_connections"

// sealedTokens are the columns of github_connections that hold a sealed token, each with the token's kind.
var sealedTokens = map[string]string{"access_token": "access", "refresh_token": "refresh"}

// OpenRows opens the GitHub tokens the rows hold sealed. A token that does not open differs from every other.
func (c *Context) OpenRows(changes []Change) []Change {
	if !slices.ContainsFunc(changes, func(written Change) bool { return written.Table == connectionsTable }) {
		return changes
	}
	changes = slices.Clone(changes)
	for k, written := range changes {
		if written.Table == connectionsTable {
			changes[k].Old, changes[k].New = c.openTokens(written.Old), c.openTokens(written.New)
		}
	}
	return changes
}

func (c *Context) openTokens(row map[string]any) map[string]any {
	row = maps.Clone(row)
	of := sidebyside.GitHubConnection{Issuer: Plain(row["issuer"]), Subject: Plain(row["subject"]), UserID: Plain(row["github_user_id"])}
	for column, kind := range sealedTokens {
		sealed, held := row[column].(string)
		if !held {
			continue
		}
		if token, err := sidebyside.OpenGitHubToken(c.gitHubTokenKey, kind, of, sealed); err == nil {
			row[column] = map[string]any{"opened": token}
		} else {
			row[column] = map[string]any{"unopened": sealed, "why": err.Error()}
		}
	}
	return row
}
