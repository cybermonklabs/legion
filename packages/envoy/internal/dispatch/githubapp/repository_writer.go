package githubapp

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// errRepositoryTokensOnly is a repository writer's answer to a call for an installation-wide
// token (NewRepositoryWriter).
var errRepositoryTokensOnly = errors.New("this App's client mints only tokens that name one repository")

// NewRepositoryWriter builds a client of app, an App other than the primary one, whose every token
// names one repository by its name and holds only what its mint asks for: the repository-scoped
// mints (RepositoryChecksToken, RepositoryContentsWriteToken, RepositoryWorkflowsWriteToken,
// RepositoryQueueToken and RepositoryQueueWorkflowsToken) never mint the installation-wide token
// first to read the repository's ID, and refuse a mint answer that lists no repository rather
// than read the list with the new token, so a mint sends only calls under the App's JWT and
// spends nothing of the installation's budget; the installation-wide token (Token,
// RepositoryToken) is refused. Its App JWT calls are held and recorded under AppIDScope, as a
// cancel client's are. base and options are New's. It needs the App's client ID, which names the
// App in its JWT, its private key, and its numeric ID.
func NewRepositoryWriter(app *auth.AppConfig, base string, options ...Option) (*Client, error) {
	if app == nil || app.ClientID == "" || app.PEM == "" || app.ID <= 0 {
		return nil, errors.New("a repository writer's App needs its client ID, its private key and its numeric App ID")
	}
	client, err := New(app, base, options...)
	if err != nil {
		return nil, err
	}
	client.appScope = AppIDScope(app.ID)
	client.repositoryTokensOnly = true
	return client, nil
}
