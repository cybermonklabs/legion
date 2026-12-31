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
	if len(causes) != 0 {
		githubreads.NoteFailure(ctx, githubreads.OfKind(githubreads.Refused, errors.Join(causes...)))
	}
}

func onAccount(defaults []string, account string) []string {
	var on []string
	for _, repository := range defaults {
		if owner, _, _ := strings.Cut(repository, "/"); owner == account {
			on = append(on, repository)
		}
	}
	return on
}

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
