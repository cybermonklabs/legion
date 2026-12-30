package privateprojects

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const (
	lateAfter = 90 * time.Minute
	lateEvery = time.Minute
	lateRead  = 10 * time.Second
)

const (
	lateLine       = "dispatch: a project has been going private for more than 90 minutes"
	lateUnreadLine = "dispatch: which projects have been going private for too long was not read; Dispatch reads it again in a minute"
)

var lateProjects = `
	select p.key, newest.revision, newest.asked_at, array(
		` + access.UnacknowledgedStoresSQL("$1", "p.key", "newest.revision") + `)
	from projects p
	join lateral (
		select revision, state, asked_at from project_privacy_preparations
		where project_key = p.key order by revision desc limit 1) newest on true
	where p.visibility = 'private' and newest.state = 'preparing'
		and newest.asked_at < clock_timestamp() - make_interval(secs => $2)
	order by p.key`

type lateProject struct {
	key      string
	revision int64
	askedAt  time.Time
	stores   []string
}

func (c *Count) nameTheLate(ctx context.Context) time.Time {
	next := c.config.Clock.Now().Add(lateEvery)
	late, err := c.readLate(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.config.Logger.Warn(lateUnreadLine, "error", err)
		}
		return next
	}
	for _, project := range late {
		missing, envoy, eventStore := c.missingLate(project)
		c.config.Logger.Warn(lateLine, "project", project.key, "since", project.askedAt.UTC().Format(time.RFC3339),
			"missing", strings.Join(missing, ", "), "envoy", envoy, "event_store", eventStore)
	}
	return next
}

func (c *Count) readLate(ctx context.Context) ([]lateProject, error) {
	ctx, cancel := context.WithTimeout(ctx, lateRead)
	defer cancel()
	rows, err := c.config.DB.Query(ctx, lateProjects, c.config.Stores, lateAfter.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (lateProject, error) {
		var project lateProject
		err := row.Scan(&project.key, &project.revision, &project.askedAt, &project.stores)
		return project, err
	})
}

func (c *Count) missingLate(project lateProject) (missing []string, envoy, eventStore string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	missing = project.stores
	if len(c.config.Stores) == 0 {
		missing = append(missing, missingStores)
	}
	count := c.countOf(project.key, project.revision)
	if c.isThrough(count) {
		for _, name := range count.missing {
			if !slices.Contains(c.config.Stores, name) {
				missing = append(missing, name)
			}
		}
		if count.unconfirmed != nil {
			envoy = count.unconfirmed.Error()
		}
	} else {
		missing = append(missing, missingEnvoy)
		envoy = c.envoyTrouble(project.key, count)
		if envoy == "" {
			envoy = "its waiting time runs since " + laterOf(count.began, c.quiet.since).UTC().Format(time.RFC3339)
		}
	}
	if c.eventStore.err != nil {
		eventStore = c.eventStore.err.Error()
	}
	slices.Sort(missing)
	return slices.Compact(missing), envoy, eventStore
}
