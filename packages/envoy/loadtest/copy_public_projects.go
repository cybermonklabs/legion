package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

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

// publicProjects is what public-projects.sql prints, with Count and CreatedAt where another writer gives
// them. It lists the public projects and not the private ones, so that the file, which is kept beside a
// run's inputs, names no private project.
type publicProjects struct {
	ReadAt    time.Time            `json:"read_at"`
	Keys      []string             `json:"public_projects"`
	Count     *int                 `json:"count,omitempty"`
	CreatedAt map[string]time.Time `json:"created_at,omitempty"`
}

// readPublicProjects refuses a file that cannot vouch for a copy at now.
func readPublicProjects(path string, now time.Time) (publicProjects, error) {
	r, err := parsePublicProjects(path)
	if err != nil {
		return publicProjects{}, err
	}
	if age := now.Sub(r.ReadAt); age < 0 || age > publicProjectsLife {
		return publicProjects{}, fmt.Errorf("-public-projects %s was read at %s, which is not within the 24 hours before %s; %s",
			path, stampUTC(r.ReadAt), stampUTC(now), publicProjectsRemedy)
	}
	return r, nil
}

// parsePublicProjects takes a list of any age. Its errors quote nothing of the file: one made with another
// query could hold a private project's key.
func parsePublicProjects(path string) (publicProjects, error) {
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
		return publicProjects{}, fmt.Errorf("-public-projects %s does not hold a read_at and the keys public_projects, alone or with a count and created_at; %s", path, publicProjectsRemedy)
	}
	if len(r.Keys) == 0 {
		return publicProjects{}, fmt.Errorf("-public-projects %s names no project, so the login that read it saw none; %s", path, publicProjectsRemedy)
	}
	if r.Count != nil && *r.Count != len(r.Keys) {
		return publicProjects{}, fmt.Errorf("-public-projects %s lists %d projects and gives their count as %d, so its list is not whole; %s", path, len(r.Keys), *r.Count, publicProjectsRemedy)
	}
	if r.CreatedAt != nil && (!slices.Equal(slices.Sorted(maps.Keys(r.CreatedAt)), slices.Sorted(slices.Values(r.Keys))) ||
		slices.ContainsFunc(r.Keys, func(key string) bool { return r.CreatedAt[key].IsZero() || r.CreatedAt[key].After(r.ReadAt) })) {
		return publicProjects{}, fmt.Errorf("-public-projects %s does not give each project of its list, and no other, a created_at up to its read_at; %s", path, publicProjectsRemedy)
	}
	return r, nil
}

func (r publicProjects) end() time.Time { return r.ReadAt.Add(publicProjectsLife) }

// requireAll refuses a copy that holds one of keys though production does not show it as public. It
// gives their number alone, since each is now a private project's key.
func (r publicProjects) requireAll(keys []string) error {
	closed := len(without(keys, r.Keys))
	if closed == 0 {
		return nil
	}
	return fmt.Errorf("projects of this copy that are not public in production, as read at %s: %d; %s", stampUTC(r.ReadAt), closed, closedProjectsRemedy)
}

func without(keys, others []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return slices.Contains(others, key) })
}

const (
	acceptPrivateFlag       = "accept-private-projects"
	acceptPrivateReasonFlag = "accept-private-reason"
)

type acceptedPrivateProjects struct {
	Listed    int    `json:"listed"`
	NotPublic *int   `json:"not_public,omitempty"`
	Reason    string `json:"reason"`
	keys      []string
}

func acceptPrivateFlags(fs *flag.FlagSet) {
	fs.String(acceptPrivateFlag, "", "a file of project keys, one a line: the projects of the database that the copy keeps, each unscrubbed, though production has made it private since the recovery point or makes it private before the copy ends. One that is public still passes, and a key that the database does not hold is refused. No message, log or record names a key of the file, only how many it lists and how many of those are not public (with -"+acceptPrivateReasonFlag+")")
	fs.String(acceptPrivateReasonFlag, "", "why -"+acceptPrivateFlag+" keeps those projects, one line of text that holds none of their keys, which the log prints and the copy's source records (required with -"+acceptPrivateFlag+")")
}

func acceptedPrivateOf(fs *flag.FlagSet) (*acceptedPrivateProjects, error) {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == acceptPrivateFlag || f.Name == acceptPrivateReasonFlag })
	if !given {
		return nil, nil
	}
	return readAcceptedPrivate(fs.Lookup(acceptPrivateFlag).Value.String(), fs.Lookup(acceptPrivateReasonFlag).Value.String())
}

func readAcceptedPrivate(path, reason string) (*acceptedPrivateProjects, error) {
	reason = strings.TrimSpace(reason)
	if path == "" || reason == "" {
		return nil, fmt.Errorf("-%s FILE and -%s TEXT are given together or not at all", acceptPrivateFlag, acceptPrivateReasonFlag)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		var at *os.PathError
		if errors.As(err, &at) {
			err = at.Err
		}
		return nil, fmt.Errorf("-%s names no file that can be read, and what it was given is not printed: %w", acceptPrivateFlag, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("-%s is an empty file: it holds a project key on each line", acceptPrivateFlag)
	}
	a := &acceptedPrivateProjects{Reason: reason}
	for i, key := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		switch {
		case !legionProjectKey.MatchString(key):
			return nil, fmt.Errorf("-%s: line %d is no project key, and it is not printed", acceptPrivateFlag, i+1)
		case slices.Contains(a.keys, key):
			return nil, fmt.Errorf("-%s: line %d repeats the project key of an earlier line", acceptPrivateFlag, i+1)
		}
		a.keys = append(a.keys, key)
	}
	a.Listed = len(a.keys)
	switch {
	case strings.ContainsAny(a.Reason, "\r\n"):
		return nil, fmt.Errorf("-%s is one line of text that says why", acceptPrivateReasonFlag)
	case a.reasonHoldsKey():
		return nil, fmt.Errorf("-%s holds a key of -%s, which the log and the copy's record would then print: say why without it", acceptPrivateReasonFlag, acceptPrivateFlag)
	}
	return a, nil
}

func (a *acceptedPrivateProjects) reasonHoldsKey() bool {
	words := strings.FieldsFunc(a.Reason, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return slices.ContainsFunc(a.keys, func(key string) bool {
		return strings.Contains(a.Reason, key) || slices.ContainsFunc(words, func(word string) bool { return strings.EqualFold(word, key) })
	})
}

func (a *acceptedPrivateProjects) takeFrom(kept []string, reading publicProjects) (recorded *acceptedPrivateProjects, left []string, err error) {
	if a == nil {
		return nil, kept, nil
	}
	if missing := len(without(a.keys, kept)); missing > 0 {
		return nil, nil, fmt.Errorf("projects of -%s that this copy does not hold under their own keys: %d; the database holds none by that key, or the scrub replaces it", acceptPrivateFlag, missing)
	}
	closed := len(without(a.keys, reading.Keys))
	return &acceptedPrivateProjects{Listed: a.Listed, NotPublic: &closed, Reason: a.Reason}, without(kept, a.keys), nil
}

func (a *acceptedPrivateProjects) requireHeld(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, `select key from public.projects`)
	if err != nil {
		return fmt.Errorf("read the restored database's projects: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the restored database's projects: %w", err)
	}
	if missing := len(without(a.keys, held)); missing > 0 {
		return fmt.Errorf("projects of -%s that the restored database does not hold: %d; the dump is loaded and its source is recorded, with no project accepted", acceptPrivateFlag, missing)
	}
	return nil
}

func (rec *copyRecord) takesAccepted(opts copyOptions) bool {
	saved, given := rec.Source.AcceptedPrivateProjects, opts.AcceptPrivate
	if saved == nil {
		return given == nil || rec.Multiple == 0 && !opts.ScrubOnly
	}
	return given != nil && saved.Listed == given.Listed && saved.Reason == given.Reason
}

// requirePublicProjects refuses a database of production's data that holds a project which is neither
// public in production now nor accepted by the run. The scrub took out the projects that were private
// at the recovery point; one that turned private later stands in the copy as it was written. It gives
// what the copy's source records of the accepted projects.
func requirePublicProjects(ctx context.Context, database *store.Store, target copyTarget, opts copyOptions, now time.Time, logger *log.Logger) (*acceptedPrivateProjects, error) {
	src, restored, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	if madeUp := src.Kind == copySourceSeed || !restored && target.targetKind() != "cloudsql"; madeUp {
		if opts.AcceptPrivate != nil {
			return nil, fmt.Errorf("-%s goes with production's data alone: no reading says which projects of a made-up seed are public", acceptPrivateFlag)
		}
		return nil, nil
	}
	if len(opts.PrivateProjects) > 0 {
		return nil, fmt.Errorf("-private-projects takes none alone on production's data: the copy finds the projects that were private at the recovery point by itself, and for one that turned private later, %s", closedProjectsRemedy)
	}
	if opts.PublicProjects == "" {
		return nil, fmt.Errorf("-public-projects FILE is required on production's data; %s", publicProjectsRemedy)
	}
	reading, err := readPublicProjects(opts.PublicProjects, now)
	if err != nil {
		return nil, err
	}
	kept, err := unscrubbedProjects(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	accepted, left, err := opts.AcceptPrivate.takeFrom(kept, reading)
	if err != nil {
		return nil, err
	}
	if err := reading.requireAll(left); err != nil {
		return nil, err
	}
	censuses, err := heldCensuses(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(censuses, func(rec copyRecord) bool { return !rec.takesAccepted(opts) }) {
		return nil, fmt.Errorf("the copy records another number or reason of the projects of -%s than this run gives, and neither is printed: give each run of a copy the same list and -%s, or neither; "+
			"where a copy ended after -scrub-only with none recorded, the run that multiplies it may bring the first list", acceptPrivateFlag, acceptPrivateReasonFlag)
	}
	if accepted != nil {
		logger.Printf("kept unscrubbed by -%s: %d projects listed, %d of them not public in production, as read at %s; %s",
			acceptPrivateFlag, accepted.Listed, *accepted.NotPublic, stampUTC(reading.ReadAt), accepted.Reason)
	}
	return accepted, nil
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
	private := store.HiddenProjectSQL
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
