package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// publicProjectsLife bounds how long a project that production has closed since the reading can still
// be served from a copy.
const publicProjectsLife = 24 * time.Hour

const (
	publicProjectsRemedy = "make it again with public-projects.sql"
	closedProjectsRemedy = "delete this copy and take a newer recovery point"
)

// publicProjects is what public-projects.sql prints. It lists the public projects and not the private
// ones, since the file is kept beside a run's inputs, where no private project's key may stand.
type publicProjects struct {
	ReadAt time.Time `json:"read_at"`
	Keys   []string  `json:"public_projects"`
}

// readPublicProjects refuses a file that cannot vouch for a copy at now. Its errors quote nothing of
// the file: one made with another query could hold a private project's key.
func readPublicProjects(path string, now time.Time) (publicProjects, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return publicProjects{}, fmt.Errorf("-public-projects: %w; %s", err, publicProjectsRemedy)
	}
	var r publicProjects
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&r)
	if _, more := decoder.Token(); err != nil || !errors.Is(more, io.EOF) || r.ReadAt.IsZero() ||
		slices.ContainsFunc(r.Keys, func(key string) bool { return !legionProjectKey.MatchString(key) }) {
		return publicProjects{}, fmt.Errorf("-public-projects %s does not hold a read_at and the keys public_projects alone; %s", path, publicProjectsRemedy)
	}
	if len(r.Keys) == 0 {
		return publicProjects{}, fmt.Errorf("-public-projects %s names no project, so the login that read it saw none; %s", path, publicProjectsRemedy)
	}
	if age := now.Sub(r.ReadAt); age < 0 || age > publicProjectsLife {
		return publicProjects{}, fmt.Errorf("-public-projects %s was read at %s, which is not within the 24 hours before %s; %s",
			path, stampUTC(r.ReadAt), stampUTC(now), publicProjectsRemedy)
	}
	return r, nil
}

func (r publicProjects) end() time.Time { return r.ReadAt.Add(publicProjectsLife) }

// requireAll refuses a copy that holds one of keys though production does not show it as public. It
// gives their number alone, since each is now a private project's key.
func (r publicProjects) requireAll(keys []string) error {
	closed := 0
	for _, key := range keys {
		if !slices.Contains(r.Keys, key) {
			closed++
		}
	}
	if closed == 0 {
		return nil
	}
	return fmt.Errorf("projects of this copy that are not public in production, as read at %s: %d; %s", stampUTC(r.ReadAt), closed, closedProjectsRemedy)
}

// requirePublicProjects refuses a database of production's data that holds a project which is not
// public in production now. The scrub took out the projects that were private at the recovery point;
// one that turned private later stands in the copy as it was written.
func requirePublicProjects(ctx context.Context, database *store.Store, target copyTarget, opts copyOptions, now time.Time) error {
	src, restored, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return err
	}
	if madeUp := src.Kind == copySourceSeed || !restored && target.targetKind() != "cloudsql"; madeUp {
		return nil
	}
	if len(opts.PrivateProjects) > 0 {
		return fmt.Errorf("-private-projects takes none alone on production's data: the copy finds the projects that were private at the recovery point by itself, and for one that turned private later, %s", closedProjectsRemedy)
	}
	if opts.PublicProjects == "" {
		return fmt.Errorf("-public-projects FILE is required on production's data; %s", publicProjectsRemedy)
	}
	reading, err := readPublicProjects(opts.PublicProjects, now)
	if err != nil {
		return err
	}
	kept, err := unscrubbedProjects(ctx, database.Pool)
	if err != nil {
		return err
	}
	return reading.requireAll(kept)
}

// productionProjects lists the projects that a finished copy holds under production's own keys.
func (rec copyRecord) productionProjects() []string {
	var keys []string
	for _, span := range rec.ProjectSpans {
		if !slices.Contains(append([]string{probeProjectA, probeProjectB}, rec.PrivateProjects...), span.Project) {
			keys = append(keys, span.Project)
		}
	}
	return keys
}

// unscrubbedProjects lists the projects that stand in the database under production's own keys. Once
// the scrub has replaced the private keys, only the census says which ones it made up: a window needs
// every project of the copy public, so their visibility no longer tells.
func unscrubbedProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
	var copied bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&copied); err != nil {
		return nil, fmt.Errorf("look up public.loadtest_copy_progress: %w", err)
	}
	private := `p.visibility = 'private'`
	if copied {
		private = `case when exists (select 1 from public.loadtest_copy_progress where step in ('` + copyStepScrub + `', '` + copyStepScrubIDs + `'))
			then exists (select 1 from public.loadtest_copy_progress where step = '` + copyStepCensus + `' and record->'private_projects' ? p.key)
			else ` + private + ` end`
	}
	rows, err := pool.Query(ctx, `select p.key from projects p where p.key <> all($1::text[]) and not `+private, []string{probeProjectA, probeProjectB})
	if err != nil {
		return nil, fmt.Errorf("read the copy's projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the copy's projects: %w", err)
	}
	return keys, nil
}
