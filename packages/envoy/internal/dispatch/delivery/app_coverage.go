package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const AppCoverageCaller = "app_coverage"

const AppCheckInterval = time.Hour

type ProjectAppCoverage struct {
	checkedAt time.Time
}

func (c *ProjectAppCoverage) Check(ctx context.Context, now time.Time, pool *store.Pool, github *githubapp.Client, logger *slog.Logger, caller string) {
	if !c.checkedAt.IsZero() && now.Sub(c.checkedAt) < AppCheckInterval {
		return
	}
	defaults, err := projectDefaults(ctx, pool)
	if err != nil {
		logger.Warn(caller+" did not read the repositories projects default to", "error", err)
		return
	}
	if len(defaults) == 0 {
		c.checkedAt = now
		return
	}
	installations, err := github.ListInstallations(ctx)
	if err != nil {
		logger.Warn(caller+" did not read the App's installations", "error", err)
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
		repositories, err := github.ListInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			unread[account] = struct{}{}
			logger.Warn(caller+" did not read the repositories of an App installation",
				"installation", installation.ID, "account", installation.AccountLogin,
				"defaults_unchecked", strings.Join(onAccount(defaults, account), ","), "error", err)
			continue
		}
		for _, repository := range repositories {
			installed[strings.ToLower(repository)] = struct{}{}
		}
	}
	c.checkedAt = now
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
		logger.Warn(caller+" skipped a repository whose App installation is suspended",
			"account", account, "defaults_unchecked", strings.Join(repositories, ","))
		causes = append(causes, fmt.Errorf("the App installation on %s is suspended, so the check skipped %s",
			account, strings.Join(repositories, ", ")))
	}
	if len(missing) != 0 {
		logger.Warn(caller+" skipped a repository it holds no token for",
			"repositories_without_app", strings.Join(missing, ","), "count", len(missing))
		causes = append(causes, fmt.Errorf("the App is installed on no repository of %s, which a project defaults to", strings.Join(missing, ", ")))
	}
	githubreads.NoteFailure(ctx, githubreads.OfKind(githubreads.Refused, errors.Join(causes...)))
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

func projectDefaults(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select distinct lower(default_repo) from projects where default_repo is not null`)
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
