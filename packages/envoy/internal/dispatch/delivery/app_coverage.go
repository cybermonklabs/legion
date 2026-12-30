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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AppCheckInterval is the minimum interval between completed App coverage checks.
const AppCheckInterval = time.Hour

// CheckProjectAppCoverage checks project defaults once an hour per App across callers.
func CheckProjectAppCoverage(ctx context.Context, now time.Time, pool *store.Pool, github *githubapp.Client, logger *slog.Logger, caller string) {
	app := github.AppClientID()
	var reservation time.Time
	err := pool.QueryRow(ctx, `
		insert into github_app_coverage (app_client_id, reserved_until)
		values ($1, statement_timestamp() + interval '10 minutes')
		on conflict (app_client_id) do update set reserved_until = excluded.reserved_until
		where (github_app_coverage.checked_at is null or github_app_coverage.checked_at <= $2)
			and (github_app_coverage.reserved_until is null or github_app_coverage.reserved_until <= statement_timestamp())
		returning reserved_until`, app, now.Add(-AppCheckInterval)).Scan(&reservation)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		logger.Warn(caller+" did not reserve the App coverage check", "error", err)
		return
	}

	ctx, stop := context.WithDeadline(ctx, reservation)
	defer stop()
	ctx, waitForReads := githubapp.TrackSharedReads(ctx, reservation)
	var checkedAt, retryAt *time.Time
	finishCheck := func() {
		waitForReads()
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(finish, `
			update github_app_coverage
			set reserved_until = $4, checked_at = coalesce($3, checked_at)
			where app_client_id = $1 and reserved_until = $2`, app, reservation, checkedAt, retryAt); err != nil {
			logger.Warn(caller+" did not finish the App coverage check", "error", err)
		}
	}
	defer func() {
		if ctx.Err() != nil {
			go finishCheck()
			return
		}
		finishCheck()
	}()

	defaults, err := projectDefaults(ctx, pool)
	if err != nil {
		logger.Warn(caller+" did not read the repositories projects default to", "error", err)
		return
	}
	if len(defaults) == 0 {
		checkedAt = &now
		return
	}
	installations, err := github.ListInstallations(ctx)
	if err != nil {
		logger.Warn(caller+" did not read the App's installations", "error", err)
		return
	}
	defaultsByOwner := make(map[string][]string)
	for _, repository := range defaults {
		owner, _, _ := strings.Cut(repository, "/")
		defaultsByOwner[owner] = append(defaultsByOwner[owner], repository)
	}
	installed := map[string]struct{}{}
	unread := map[string]struct{}{}
	suspended := map[string]string{}
	for _, installation := range installations {
		account := strings.ToLower(installation.AccountLogin)
		accountDefaults := defaultsByOwner[account]
		if account != "" && len(accountDefaults) == 0 {
			continue
		}
		if !installation.Live() {
			suspended[account] = installation.AccountLogin
			continue
		}
		repositories, err := github.ListInstallationRepositoriesByID(ctx, installation.ID)
		if err != nil {
			if ctx.Err() != nil {
				githubreads.NoteFailure(ctx, err)
				return
			}
			if limited, ok := githubapp.AsRateLimit(err); ok {
				due := time.Now().Add(limited.Wait)
				if retryAt == nil || due.After(*retryAt) {
					retryAt = &due
				}
			}
			unread[account] = struct{}{}
			logger.Warn(caller+" did not read the repositories of an App installation",
				"installation", installation.ID, "account", installation.AccountLogin,
				"defaults_unchecked", strings.Join(accountDefaults, ","), "error", err)
			continue
		}
		for _, repository := range repositories {
			installed[strings.ToLower(repository)] = struct{}{}
		}
	}
	if retryAt == nil {
		checkedAt = &now
	}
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
	githubreads.NoteFailure(ctx, errors.Join(causes...))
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
