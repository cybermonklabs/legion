package goingrun

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// Sources says which projects something that a run's worker is given came from: those that Named lists, and with Every
// each one that the run's caller sees, for an answer that doesn't say which.
type Sources struct {
	Named []string
	Every bool
}

var noteSources = `
	with held as materialized (
		select id, lease_ends_at from going_runs
		where id = $1::uuid and lease_token = $2::uuid and state = 'working'
		for no key update
	), live as materialized (
		select id from held where lease_ends_at > clock_timestamp()
	), reading as materialized (
		select ` + access.ResolveArgumentSQL("$3") + ` as viewer
	), sources as materialized (
		select array(select p.key from projects p, reading
			where ($6::boolean or p.key = any($5::text[])) and (` + access.ProjectClause("p.key", "$4") + `
				or ` + access.ProjectClause("p.key", "reading.viewer") + `)) as keys
	), noted as (
		update going_runs r set copied_project_keys = r.copied_project_keys ||
			array(select unnest(sources.keys) except select unnest(r.copied_project_keys))
		from live, sources
		where r.id = live.id and (r.copied_project_keys @> sources.keys) is not true
	)
	select 1 from live`

// NoteSources adds the projects of sources to those that run id was given something of, under its live lease, so that
// visibleRun holds its readers to them. Its worker is given nothing before this has returned. It leaves out a project that
// caller sees neither now nor in seen, their view from before the answer was made, and a name that no project has. Without
// a live lease it notes nothing and returns pgx.ErrNoRows.
func NoteSources(ctx context.Context, q store.Queryer, id, token string, caller model.Actor, seen model.Viewer, sources Sources) error {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return err
	}
	var held int
	return q.QueryRow(ctx, noteSources, id, token, credential, access.VisibilityArgument(seen), sources.Named, sources.Every).Scan(&held)
}
