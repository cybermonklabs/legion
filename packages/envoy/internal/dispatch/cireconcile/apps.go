package cireconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
)

// AppCheckInterval is how often at most a pass compares the repositories projects default to with
// the repositories the App is installed on (checkApp).
const AppCheckInterval = time.Hour

// checkApp names, at WARN, every repository a project defaults to that the App is installed on
// nowhere, at most once each AppCheckInterval. A project's default repository is a person's
// statement that the project's work is done there, and with the App missing GitHub sends Dispatch
// no event of it and mints no token for it: no pull request of it ever becomes a row, so no pass
// would read it and nothing else would say so. A person mends it by installing the App on the
// repository or changing the default.
//
// It reads every installation of the App (githubapp.Client.ListInstallations) and each one's
// repositories (ListInstallationRepositoriesByID), both from the client's cache where it is
// fresh, so a check costs one call for the list and one for each installation at most. A
// repository an issue names and no project defaults to is left out: it is any `owner/name` a person
// or an agent wrote, and one the App is not on refuses that issue no work. A check that cannot
// read the installations says so at WARN and is made again at the next pass. An installation
// whose repositories it cannot read -- GitHub mints no token for a suspended one -- is named at
// WARN with its account and the repositories projects default to on that account, which the check
// cannot see, and the check goes on with the other installations: an installation is on one
// account, so a default on any other account is still checked. The names are compared without
// case, as GitHub compares them.
func (r *Reconciler) checkApp(ctx context.Context) {
	now := r.clock()
	if !r.appCheckedAt.IsZero() && now.Sub(r.appCheckedAt) < AppCheckInterval {
		return
	}
	defaults, err := projectDefaults(ctx, r)
	if err != nil {
		r.Logger.Warn("ci reconcile did not read the repositories projects default to", "error", err)
		return
	}
	if len(defaults) == 0 {
		r.appCheckedAt = now
		return
	}
	installations, err := r.GitHub.ListInstallations(ctx)
	if err != nil {
		r.Logger.Warn("ci reconcile did not read the App's installations", "error", err)
		return
	}
	installed := map[string]struct{}{}
	unread := map[string]struct{}{}
	for _, installation := range installations {
		repositories, err := r.GitHub.ListInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			account := strings.ToLower(installation.AccountLogin)
			unread[account] = struct{}{}
			r.Logger.Warn("ci reconcile did not read the repositories of an App installation",
				"installation", installation.ID, "account", installation.AccountLogin,
				"defaults_unchecked", strings.Join(onAccount(defaults, account), ","), "error", err)
			continue
		}
		for _, repository := range repositories {
			installed[strings.ToLower(repository)] = struct{}{}
		}
	}
	r.appCheckedAt = now
	var missing []string
	for _, repository := range defaults {
		owner, _, _ := strings.Cut(repository, "/")
		_, found := installed[repository]
		_, unchecked := unread[owner]
		if !found && !unchecked {
			missing = append(missing, repository)
		}
	}
	if len(missing) == 0 {
		return
	}
	r.Logger.Warn("ci reconcile skipped a repository it holds no token for",
		"repositories_without_app", strings.Join(missing, ","), "count", len(missing))
	githubreads.NoteFailure(ctx, fmt.Errorf("the App is installed on no repository of %s, which a project defaults to", strings.Join(missing, ", ")))
}

// onAccount is each of defaults, lower-cased `owner/name` names, whose owner is account.
func onAccount(defaults []string, account string) []string {
	var on []string
	for _, repository := range defaults {
		if owner, _, _ := strings.Cut(repository, "/"); owner == account {
			on = append(on, repository)
		}
	}
	return on
}

// projectDefaults is every repository a project defaults to, lower-cased, each once, in order.
func projectDefaults(ctx context.Context, r *Reconciler) ([]string, error) {
	rows, err := r.Pool.Query(ctx, `select distinct lower(default_repo) from projects where default_repo is not null`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var defaults []string
	for rows.Next() {
		var repository string
		if err := rows.Scan(&repository); err != nil {
			return nil, err
		}
		defaults = append(defaults, repository)
	}
	slices.Sort(defaults)
	return defaults, rows.Err()
}
