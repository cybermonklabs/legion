package comparison

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

const connectionsTable = "github_connections"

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

type sealedToken struct {
	held   map[string]any
	sealed string
}

func (t sealedToken) MarshalJSON() ([]byte, error) { return json.Marshal(t.held) }

func sameStored(l, r any) bool {
	left, _ := l.(sealedToken)
	right, _ := r.(sealedToken)
	return left.sealed == right.sealed && Render(l) == Render(r)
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
			row[column] = sealedToken{held: map[string]any{"opened": token}, sealed: sealed}
		} else {
			row[column] = sealedToken{held: map[string]any{"unopened": sealed, "why": err.Error()}, sealed: sealed}
		}
	}
	return row
}
