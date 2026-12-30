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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AppCoverageCaller is the caller kind that the GitHub calls of AppCoverage count under
// (githubrate.WithCaller).
const AppCoverageCaller = "app_coverage"

// AppCheckInterval is the least time between two checks of one AppCoverage.
const AppCheckInterval = time.Hour

// AppCoverage warns of each repository that a project defaults to and that no live installation of
// the App covers. The failure that it notes for the pass (githubreads.NoteFailure) names the same
// repositories, so GET /healthz answers them under delivery_reconcile.
type AppCoverage struct {
	pool      *store.Pool
	client    *githubapp.Client
	logger    *slog.Logger
	clock     clock.Clock
	checkedAt time.Time
}

// NewAppCoverage is an AppCoverage that has not checked yet, on the real clock.
func NewAppCoverage(pool *store.Pool, client *githubapp.Client, logger *slog.Logger) *AppCoverage {
	return &AppCoverage{pool: pool, client: client, logger: logger, clock: clock.Real()}
}

// WithAppCoverage makes each pass run coverage after its close step and before it reads the
// delivery settings, so the check runs with no settings saved. Without it a pass checks nothing.
func (r *Reconcile) WithAppCoverage(coverage *AppCoverage) *Reconcile {
	r.appCoverage = coverage
	return r
}

func (r *Reconcile) checkAppCoverage(ctx context.Context) {
	if r.appCoverage == nil {
		return
	}
	r.appCoverage.check(githubrate.WithCaller(ctx, AppCoverageCaller))
}

func (c *AppCoverage) check(ctx context.Context) {
	now := c.clock.Now()
	if !c.checkedAt.IsZero() && now.Sub(c.checkedAt) < AppCheckInterval {
		return
	}
	defaults, err := c.projectDefaults(ctx)
	if err != nil {
		c.logger.Warn("dispatch: delivery reconcile did not read the repositories projects default to", "error", err)
		return
	}
	if len(defaults) == 0 {
		c.checkedAt = now
		return
	}
	installations, err := c.client.ListInstallations(ctx)
	if err != nil {
		c.logger.Warn("dispatch: delivery reconcile did not read the App's installations", "error", err)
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
		repositories, err := c.client.ListInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			unread[account] = struct{}{}
			c.logger.Warn("dispatch: delivery reconcile did not read the repositories of an App installation",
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
		c.logger.Warn("dispatch: delivery reconcile skipped a repository whose App installation is suspended",
			"account", account, "defaults_unchecked", strings.Join(repositories, ","))
		causes = append(causes, fmt.Errorf("the App installation on %s is suspended, so the check skipped %s",
			account, strings.Join(repositories, ", ")))
	}
	if len(missing) != 0 {
		c.logger.Warn("dispatch: delivery reconcile skipped a repository it holds no token for",
			"repositories_without_app", strings.Join(missing, ","), "count", len(missing))
		causes = append(causes, fmt.Errorf("the App is installed on no repository of %s, which a project defaults to", strings.Join(missing, ", ")))
	}
	githubreads.NoteFailure(ctx, errors.Join(causes...))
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

func (c *AppCoverage) projectDefaults(ctx context.Context) ([]string, error) {
	rows, err := c.pool.Query(ctx, `select distinct lower(default_repo) from projects where default_repo is not null`)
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
