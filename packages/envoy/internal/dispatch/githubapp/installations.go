package githubapp

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// Installation is the slice of GitHub's repository-installation response
// dispatch inspects. AccountLogin (the installation's own account -- a user or an org) is set
// only by ListInstallations (GET /app/installations), which is account-less in its own answer
// shape; RepositoryToken's own installation()/DeliveryPermissions() lookups never set it, since
// they already know the account from the owner/repo they resolved. AppID is the App's numeric id
// as the installation object names it, 0 where it names none. Permissions is the part of the
// installation's permissions Dispatch reads; Granted is every permission GitHub named for it, with
// its access, as GitHub named it (the rate reading logs them), and is empty, never nil, where
// GitHub named none.
type Installation struct {
	ID           int64
	AppID        int64
	AppSlug      string
	Permissions  auth.AppPerms
	Granted      map[string]string
	AccountLogin string
	SuspendedAt  time.Time
}

// Live reports whether GitHub has not suspended the installation.
func (i Installation) Live() bool { return i.SuspendedAt.IsZero() }

const (
	installationLookupCalls       = 1
	listingDeadlinePages          = 21
	installationListCalls         = listingDeadlinePages
	installationRepositoriesCalls = installationLookupCalls + 1 + listingDeadlinePages
)

const installationsCacheKey = "installations"

const installationsCacheTTL = 10 * time.Minute

func (c *Client) appJWT() (string, error) {
	if c == nil || c.key == nil {
		return "", ErrNoAppKey
	}
	token, err := githubappjwt.Sign(c.app.ClientID, c.key, c.now())
	if err == nil {
		c.rate.RegisterApp(token)
	}
	return token, err
}

// Installation resolves the App installation covering owner/repo and checks
// its Contents permission. A GitHub 404 is ErrNoInstallation; a suspended installation is
// ErrInstallationSuspended; a missing or "none" Contents permission is ErrNoContentsRead. Does not
// consult RepositoryToken's installationID cache (c.repositories): that cache exists
// so RepositoryToken can skip resolving owner/repo again before minting a
// token by ID, but GitHub's installation-lookup endpoint already takes
// owner/repo directly in one GET -- there is no separate "resolve the ID"
// round trip here to skip, and a permissions check must read GitHub's
// current answer every call regardless (that is this function's whole job;
// a cached ID doesn't carry cached permissions with it, and an org admin can
// revoke a permission between calls).
func (c *Client) Installation(ctx context.Context, owner, repo string) (Installation, error) {
	installation, err := c.installation(ctx, owner, repo)
	if err != nil {
		return Installation{}, err
	}
	if installation.Permissions.Contents != "read" && installation.Permissions.Contents != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoContentsRead, owner, repo)
	}
	return installation, nil
}

// DeliveryPermissions resolves the App installation covering owner/repo and checks its Actions
// and Pull-requests permissions (LEGION-567's delivery timeline: the reconcile lists workflow
// runs/jobs and merged pull requests, never Contents). A GitHub 404 is ErrNoInstallation; a
// missing or "none" Actions permission is ErrNoActionsRead; a missing or "none" Pull-requests
// permission is ErrNoPullRequestsRead -- checked in that order, so a caller showing one error at
// a time names Actions first.
func (c *Client) DeliveryPermissions(ctx context.Context, owner, repo string) (Installation, error) {
	installation, err := c.installation(ctx, owner, repo)
	if err != nil {
		return Installation{}, err
	}
	if installation.Permissions.Actions != "read" && installation.Permissions.Actions != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoActionsRead, owner, repo)
	}
	if installation.Permissions.PullRequests != "read" && installation.Permissions.PullRequests != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoPullRequestsRead, owner, repo)
	}
	return installation, nil
}

// Installed says whether the App is installed on owner/repo, from the same installation lookup
// Installation and DeliveryPermissions make, with no permission check: GitHub's 404 is false. A
// nil client is ErrNoAppKey; any other failure of the lookup is returned as it is.
func (c *Client) Installed(ctx context.Context, owner, repo string) (bool, error) {
	if _, err := c.installation(ctx, owner, repo); err != nil {
		if errors.Is(err, ErrNoInstallation) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (c *Client) installation(ctx context.Context, owner, repo string) (Installation, error) {
	if c == nil {
		return Installation{}, ErrNoAppKey
	}
	jwt, err := c.appJWT()
	if err != nil {
		return Installation{}, err
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation"
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
	if err != nil {
		return Installation{}, err
	}
	if status == http.StatusNotFound {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoInstallation, owner, repo)
	}
	if err := checkStatus(status, body); err != nil {
		return Installation{}, fmt.Errorf("GET %s: %w", ShownBody(target), err)
	}
	var payload installationPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return Installation{}, fmt.Errorf("decode installation: %w", ShownErr(err))
	}
	installation := payload.installation()
	if !installation.Live() {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrInstallationSuspended, owner, repo)
	}
	c.grants.remember(installation.ID, installation.Granted)
	return installation, nil
}

func (c *Client) installationID(ctx context.Context, owner, repo string) (int64, error) {
	if c == nil || c.key == nil {
		return 0, ErrNoAppKey
	}
	return readInstallation(ctx, c.repositories, owner+"/"+repo, func(ctx context.Context) (int64, error) {
		installation, err := c.installation(ctx, owner, repo)
		return installation.ID, err
	})
}

type installationPayload struct {
	ID      int64  `json:"id"`
	AppID   int64  `json:"app_id"`
	AppSlug string `json:"app_slug"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	Permissions installationPermissions `json:"permissions"`
	SuspendedAt time.Time               `json:"suspended_at"`
}

func (p installationPayload) installation() Installation {
	return Installation{
		ID: p.ID, AppID: p.AppID, AppSlug: p.AppSlug, Permissions: p.Permissions.read,
		Granted: p.Permissions.granted(), SuspendedAt: p.SuspendedAt,
	}
}

type installationPermissions struct {
	read  auth.AppPerms
	named map[string]string
}

type installationPermissionAccess struct {
	value string
	text  bool
}

func (a *installationPermissionAccess) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var access any
	err := jsonv2.UnmarshalDecode(dec, &access)
	a.value, a.text = access.(string)
	return err
}

// UnmarshalJSON decodes GitHub's permissions object into both its forms. The whole form is read
// as values of any kind and keeps the strings: GitHub documents a string for every permission
// today, and a value of another kind, a permission GitHub adds later, must fail no decode of an
// installation, which every path that resolves one shares (RepositoryToken, DeliveryPermissions,
// CheckSource, Installed).
func (p *installationPermissions) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.read); err != nil {
		return err
	}
	var named map[string]installationPermissionAccess
	if err := json.Unmarshal(data, &named); err != nil {
		return err
	}
	p.named = make(map[string]string, len(named))
	for permission, access := range named {
		if access.text {
			p.named[permission] = access.value
		}
	}
	return nil
}

func (p installationPermissions) granted() map[string]string {
	if p.named == nil {
		return map[string]string{}
	}
	return p.named
}

const maxInstallationEntries = 100_000

const installationListingPages = maxInstallationEntries/installationsPerPage + 1

var (
	errInstallationPages           = fmt.Errorf("%w: the App's installations did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
	errInstallationRepositoryPages = fmt.Errorf("%w: the installation's repositories did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
)

const installationsPerPage = 100

// ListInstallations lists every installation of this App (GET /app/installations,
// JWT-authenticated, paginated). It caches the answer, including an empty list, for
// installationsCacheTTL: installation membership changes on human timescales.
func (c *Client) ListInstallations(ctx context.Context) ([]Installation, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installations.get(ctx, installationsCacheKey, installationListCalls, c.listInstallations)
}

// ReadInstallations is ListInstallations as GitHub answers it now, read past the list cache and
// leaving that cache as it was. Like every installation lookup, it refreshes the grants a token
// mint can reuse.
func (c *Client) ReadInstallations(ctx context.Context) ([]Installation, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	return c.listInstallations(ctx)
}

func (c *Client) listInstallations(ctx context.Context) ([]Installation, error) {
	defer func() {
		c.mu.Lock()
		c.listedAt = c.now()
		c.mu.Unlock()
	}()
	jwt, err := c.appJWT()
	if err != nil {
		return nil, err
	}
	var installations []Installation
	var items int
	walk := pageWalk{perPage: installationsPerPage, maxPages: installationListingPages, capped: errInstallationPages, items: &items}
	err = c.walkPages("/app/installations", walk, func(target string, page int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, jwt, target, restOptions{scope: c.appScope}, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list installations (page %d): %w", page, err)
		}
		var payload []installationPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, false, fmt.Errorf("decode installations (page %d): %w", page, ShownErr(err))
		}
		items = len(payload)
		if len(payload) > maxInstallationEntries-len(installations) {
			return nil, false, fmt.Errorf("%w: the App has more than %d installations", ErrInstallationListingTooLarge, maxInstallationEntries)
		}
		for _, entry := range payload {
			installation := entry.installation()
			installation.AccountLogin = entry.Account.Login
			installations = append(installations, installation)
		}
		return response, len(payload) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	for _, installation := range installations {
		if installation.Live() {
			c.grants.remember(installation.ID, installation.Granted)
		}
	}
	c.mu.Lock()
	listed := c.onListed
	c.mu.Unlock()
	if listed != nil {
		listed(installations)
	}
	return installations, nil
}

// OnInstallationsListed has listed hear each list of the App's installations that GitHub answers
// this client, whichever caller asked for it.
func (c *Client) OnInstallationsListed(listed func([]Installation)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onListed = listed
	c.mu.Unlock()
}

// ListedRecently reports whether this client asked GitHub for the App's installations within the
// list cache's ten minutes, answered or not.
func (c *Client) ListedRecently() bool {
	_, recently := c.listed()
	return recently
}

func (c *Client) listed() (ever, recently bool) {
	if c == nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.listedAt.IsZero(), !c.listedAt.IsZero() && c.now().Sub(c.listedAt) < installationsCacheTTL
}

// relistWait bounds how long a mint waits for the list relistForGrant starts. The list goes on
// without the mint, and the mint reads its own installation's grant in the time its lookup has left.
const relistWait = 5 * time.Second

// relistForGrant lists the App's installations again for a token mint whose installation's grant
// has aged out of the grant cache, when this client has listed them before but not within the
// list cache's ten minutes. One list refreshes every live installation's grant, as the ten-minute
// list of the rate sampler it replaces did; a grant read at each mint would grow with the
// installations. The list goes through the list cache, so mints at once with the same request
// permit share one request, and a list that fails still counts as the ten minutes' list.
func (c *Client) relistForGrant(ctx context.Context) {
	if ever, recently := c.listed(); ever && !recently {
		wait, cancel := context.WithTimeout(ctx, relistWait)
		defer cancel()
		_, _ = c.ListInstallations(wait)
	}
}

// AppIdentity is the App's numeric id and its slug as GitHub's GET /app answers them to the App's
// JWT. The configuration's own id and slug can be absent (the JWT names the App by its client ID
// alone, and an end-to-end App has neither), and GitHub's answer is the one each of them is a
// copy of.
func (c *Client) AppIdentity(ctx context.Context) (id int64, slug string, err error) {
	if c == nil {
		return 0, "", ErrNoAppKey
	}
	jwt, err := c.appJWT()
	if err != nil {
		return 0, "", err
	}
	target := c.base + "/app"
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
	if err != nil {
		return 0, "", err
	}
	if err := checkStatus(status, body); err != nil {
		return 0, "", fmt.Errorf("GET %s: %w", target, err)
	}
	var payload struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, "", fmt.Errorf("decode the App: %w", ShownErr(err))
	}
	if payload.ID <= 0 || payload.Slug == "" {
		return 0, "", fmt.Errorf("GET %s answered no App id or slug", target)
	}
	return payload.ID, payload.Slug, nil
}

const installationRepositoriesPerPage = 100

// ListInstallationRepositoriesByID lists the repositories of one installation. It uses the
// installation ID to mint a token without a repository name and caches the list per installation.
func (c *Client) ListInstallationRepositoriesByID(ctx context.Context, installationID int64) ([]string, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installationRepos.get(ctx, installationID, installationRepositoriesCalls, func(ctx context.Context) ([]string, error) {
		return c.ReadInstallationRepositoriesByID(ctx, installationID)
	})
}

// ReadInstallationRepositoriesByID is ListInstallationRepositoriesByID as GitHub answers it now,
// read past the repository cache and leaving that cache as it was. The merge-state reader resolves
// a topic's lossy repository spelling from this list once for each trigger it owes, so a cached
// list taken before a repository was installed or renamed would resolve that trigger without it.
func (c *Client) ReadInstallationRepositoriesByID(ctx context.Context, installationID int64) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	token, err := c.Token(ctx, installationID)
	if err != nil {
		return nil, fmt.Errorf("mint token for installation %d: %w", installationID, err)
	}
	return listInstallationRepositories(ctx, c, token)
}

func listInstallationRepositories(ctx context.Context, c *Client, token string) ([]string, error) {
	var names []string
	walk := pageWalk{perPage: installationRepositoriesPerPage, maxPages: installationListingPages, capped: errInstallationRepositoryPages}
	err := c.walkPages("/installation/repositories", walk, func(target string, page int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token)}, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list installation repositories (page %d): %w", page, err)
		}
		var payload struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, false, fmt.Errorf("decode installation repositories (page %d): %w", page, ShownErr(err))
		}
		if len(payload.Repositories) > maxInstallationEntries-len(names) {
			return nil, false, fmt.Errorf("%w: installation covers more than %d repositories", ErrInstallationListingTooLarge, maxInstallationEntries)
		}
		for _, repository := range payload.Repositories {
			names = append(names, repository.FullName)
		}
		return response, len(payload.Repositories) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// AppID is the numeric id of the App this client signs as, 0 where its configuration names none.
func (c *Client) AppID() int64 {
	if c == nil {
		return 0
	}
	return c.app.ID
}
