package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// AppCheckInterval is how often at most a repair pass compares the repositories projects default
// to with the repositories the App is installed on (checkApp).
const AppCheckInterval = time.Hour

// checkApp names, at WARN, every repository a project defaults to that the App is installed on
// nowhere, at most once each AppCheckInterval. A project's default repository is a person's
// statement that the project's work is done there, and with the App missing GitHub sends Dispatch
// no event of it and mints no token for it: no pull request of it ever becomes a row and no
// CI-results run of it is read, and nothing else would say so. A person mends it by installing the
// App on the repository or changing the default.
//
// It reads every live installation of the App (githubapp.Client.ListInstallations) and each one's
// repositories (ListInstallationRepositoriesByID). Both listings follow GitHub's page links and
// use the client's cache when fresh. A repository that only an issue names is left out: it is any
// owner/name a person or an agent wrote, and one the App is not on refuses that issue no work.
// A check that cannot list the installations says so at WARN and is made again at the next pass.
// For a suspended installation it warns about the defaults on that account and notes the
// suspension as a GitHub read failure.
// An installation whose repositories it cannot read is named at WARN with its account and the
// repositories projects default to on that account, which the check cannot see, and the check goes
// on with the other installations: an installation is on one account, so a default on any other
// account is still checked. The names are compared without case, as GitHub compares them.
func (r *CIResultsRepair) checkApp(ctx context.Context) {
	now := r.clock()
	if !r.appCheckedAt.IsZero() && now.Sub(r.appCheckedAt) < AppCheckInterval {
		return
	}
	defaults, err := r.projectDefaults(ctx)
	if err != nil {
		r.Logger.Warn("dispatch: CI-results repair did not read the repositories projects default to", "error", err)
		return
	}
	if len(defaults) == 0 {
		r.appCheckedAt = now
		return
	}
	installations, err := r.GitHub.ListInstallations(ctx)
	if err != nil {
		r.Logger.Warn("dispatch: CI-results repair did not read the App's installations", "error", err)
		return
	}
	installed := map[string]struct{}{}
	unread := map[string]struct{}{}
	suspended := map[string]string{}
	for _, installation := range installations {
		account := strings.ToLower(installation.AccountLogin)
		if !installation.Live() {
			suspended[account] = installation.AccountLogin
			continue
		}
		repositories, err := r.GitHub.ListInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			unread[account] = struct{}{}
			r.Logger.Warn("dispatch: CI-results repair did not read the repositories of an App installation",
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
	suspendedDefaults := map[string][]string{}
	for _, repository := range defaults {
		owner, _, _ := strings.Cut(repository, "/")
		if _, found := installed[repository]; found {
			continue
		}
		if _, isSuspended := suspended[owner]; isSuspended {
			suspendedDefaults[owner] = append(suspendedDefaults[owner], repository)
		} else if _, unchecked := unread[owner]; !unchecked {
			missing = append(missing, repository)
		}
	}
	var causes []error
	for _, owner := range slices.Sorted(maps.Keys(suspendedDefaults)) {
		repositories := suspendedDefaults[owner]
		account := suspended[owner]
		r.Logger.Warn("dispatch: CI-results repair skipped a repository whose App installation is suspended",
			"account", account, "defaults_unchecked", strings.Join(repositories, ","))
		causes = append(causes, fmt.Errorf("the App installation on %s is suspended, so the check skipped %s",
			account, strings.Join(repositories, ", ")))
	}
	if len(missing) != 0 {
		r.Logger.Warn("dispatch: CI-results repair skipped a repository it holds no token for",
			"repositories_without_app", strings.Join(missing, ","), "count", len(missing))
		causes = append(causes, fmt.Errorf("the App is installed on no repository of %s, which a project defaults to", strings.Join(missing, ", ")))
	}
	// The health record keeps one cause per pass. Include both kinds of failure in one note.
	githubreads.NoteFailure(ctx, errors.Join(causes...))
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
func (r *CIResultsRepair) projectDefaults(ctx context.Context) ([]string, error) {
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
