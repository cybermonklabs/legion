package rules

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// CallerKind is who a call is made for.
type CallerKind int

const (
	// CallerDelegated is an agent's grant, which the broker's airlock states in a delegation.
	CallerDelegated CallerKind = iota + 1
)

// Caller is who a call is made for: its kind, the name its decisions are logged under ("broker:"
// and the profile, for a delegated call), and the delegation the airlock stated.
type Caller struct {
	Kind       CallerKind
	Name       string
	Delegation *gatewaywire.Delegation
}

// Token is the token a call goes out on.
type Token int

const (
	// TokenInstallation is the installation's one shared token, which reaches every repository the
	// installation does, and whose validators every caller shares.
	TokenInstallation Token = iota + 1
	// TokenScoped is a token minted for the caller's grant alone, so GitHub itself holds the call
	// to the grant's repositories and permissions.
	TokenScoped
)

// Decision is Authorize's answer. A refusal names its gatewaywire code and a reason for a person.
// Account is the lowercase login of the installation the call goes out on. CheckAccepted says the
// answer is released only where the caller's permissions satisfy GitHub's
// X-Accepted-GitHub-Permissions for it, since the installation's token holds more than the caller.
type Decision struct {
	Allow         bool
	Code, Reason  string
	Account       string
	Token         Token
	CheckAccepted bool
}

// Installations is what Authorize reads of the App's installations: whether the App is installed
// on an account, and the permissions that installation holds.
type Installations interface {
	Has(account string) bool
	Permissions(account string) map[string]string
}

func refuse(account, code, reason string) Decision {
	return Decision{Code: code, Reason: reason, Account: account}
}

// Authorize decides a call for c on rt. A delegated call always goes out on the installation of the
// account its delegation names, never on that of the path's owner, so a grant of one account never
// reaches another account's private repositories. It goes out on the installation's token where
// GitHub's answer can be held to the grant afterwards: a repository of the grant's scope, or any
// read of a grant of every repository, checked against GitHub's accepted permissions. A grant of
// named repositories reads everything else on a token of its own, which GitHub holds to its scope.
func Authorize(c Caller, rt Route, in Installations) Decision {
	d := c.Delegation
	if c.Kind != CallerDelegated || d == nil {
		return refuse("", gatewaywire.RefusalDelegationRefused, "the call states no delegation of an agent's grant")
	}
	account := strings.ToLower(d.Account)
	switch {
	case rt.Kind == RouteApp:
		return refuse(account, gatewaywire.RefusalAppRoute, "an agent's grant never reaches the App's own routes")
	case !rt.Read:
		return refuse(account, gatewaywire.RefusalMethodNotServed, "the gateway serves GET and HEAD alone")
	case !in.Has(account):
		return refuse(account, gatewaywire.RefusalUnknownInstallation, "the App has no installation on "+account)
	case d.Repositories != nil && len(d.Repositories) == 0:
		// A token asked for no repository reaches every one, so a grant that names repositories,
		// none of them this account's, reads nothing through it.
		return refuse(account, gatewaywire.RefusalRepositoryOutOfScope, "the grant names no repository of "+account)
	}
	allow := func(token Token) Decision {
		return Decision{
			Allow:         true,
			Account:       account,
			Token:         token,
			CheckAccepted: token == TokenInstallation && !holdsAll(d.Permissions, in.Permissions(account)),
		}
	}
	switch rt.Kind {
	case RouteRateLimit:
		return Decision{Allow: true, Account: account, Token: TokenInstallation}
	case RouteGraphQL:
		return allow(TokenScoped)
	case RouteRepo:
		if rt.Owner == account {
			if d.Repositories == nil || inScope(d.Repositories, rt.Owner+"/"+rt.Repo) {
				return allow(TokenInstallation)
			}
			return refuse(account, gatewaywire.RefusalRepositoryOutOfScope, "the grant names no repository "+rt.Owner+"/"+rt.Repo)
		}
	}
	// Another owner's repository, which the installation reaches only where it is public; a
	// repository named by id, which the gateway resolves to its name before it asks; and every
	// repository-less route.
	if d.Repositories == nil {
		return allow(TokenInstallation)
	}
	return allow(TokenScoped)
}

func inScope(repositories []string, repository string) bool {
	return slices.ContainsFunc(repositories, func(r string) bool { return strings.EqualFold(r, repository) })
}

// holdsAll reports whether caller holds every permission installation holds, at its level or above:
// then the installation's token reaches nothing the caller may not, and its answers need no check.
// An installation that names no permission, or one at a level unknown here, is never held.
func holdsAll(caller, installation map[string]string) bool {
	if len(installation) == 0 {
		return false
	}
	for name, level := range installation {
		if rank(level) == 0 || rank(caller[name]) < rank(level) {
			return false
		}
	}
	return true
}
