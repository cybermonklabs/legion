package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CopyKeys updates the live parent and target keys of rows below one row of parent, and the rows
// below each row it changes, in q's transaction. RowSecurityClasses defines those relationships.
// Copied words retain the keys stored with them. row names each identifying column and its value.
// Where parent holds no such row, as for a repository that no project owns, the rows below take
// what they hold without it. The caller writes the parent's own key first.
//
// A trigger that copies a key at an insert must lock the parent's row for share, so that the insert
// commits before the parent's key changes, or reads the new key.
func CopyKeys(ctx context.Context, q Queryer, parent string, row map[string]any) error {
	return RowSecurityClasses.copyKeys(ctx, q, parent, row)
}

func (l RowSecurityList) copyKeys(ctx context.Context, q Queryer, parent string, row map[string]any) error {
	return l.copyKeysBelow(parent, row, func(child, statement string, identity []byte) (bool, error) {
		changed := false
		for {
			var stale int64
			if err := q.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)", identity).Scan(&stale); err != nil {
				return false, err
			}
			if stale == 0 {
				return changed, nil
			}
			changed = true
		}
	})
}

// CopyKeysInBatches is CopyKeys in small committed batches, for a parent with more rows below it than
// one transaction should lock. Until it returns, a reader can meet some of those rows under the old
// key. A call that failed is made again.
func (s *Store) CopyKeysInBatches(ctx context.Context, parent string, row map[string]any) error {
	return RowSecurityClasses.copyKeysInBatches(ctx, s, parent, row)
}

func (l RowSecurityList) copyKeysInBatches(ctx context.Context, s *Store, parent string, row map[string]any) error {
	return l.copyKeysBelow(parent, row, func(child, statement string, identity []byte) (bool, error) {
		var place blockPlace
		return true, s.walkBlocks(ctx, blockWalk{
			over:      child,
			load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
			committed: func(reached blockPlace) { place = reached },
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
				err = tx.QueryRow(ctx, statement, first, past, identity).Scan(&stale)
				return stale, err
			},
		})
	})
}

func (l RowSecurityList) copyKeysBelow(parent string, row map[string]any, copyTo func(child, statement string, identity []byte) (bool, error)) error {
	table, found := l[parent]
	if !found || !table.Keyed() || table.View || table.PartitionOf != "" {
		return fmt.Errorf("copy keys: %q is not a keyed parent table", parent)
	}
	if len(row) == 0 {
		return fmt.Errorf("copy keys: name the row of %s whose key moved", parent)
	}
	identity, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("name the row of %s whose key moved: %w", parent, err)
	}
	matches := make([]string, 0, len(row))
	for _, column := range slices.Sorted(maps.Keys(row)) {
		name := pgx.Identifier{column}.Sanitize()
		matches = append(matches, `standing.`+name+` = (named.given).`+name)
	}
	rows := `select (coalesce(standing, named.given)).*
		from (select jsonb_populate_record(null::public.` + parent + `, $3::jsonb) as given) named
		left join public.` + parent + ` standing on ` + strings.Join(matches, " and ")

	var below func(parent, rows string, path []string) error
	below = func(parent, rows string, path []string) error {
		path = append(slices.Clone(path), parent)
		for _, child := range slices.Sorted(maps.Keys(l)) {
			table := l[child]
			seen := 0
			for _, passed := range path {
				if passed == child {
					seen++
				}
			}
			if !table.Keyed() || table.Unkeyed || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 || seen > 1 {
				continue
			}
			if table.Surface != "" && !table.Activated {
				continue
			}
			for _, from := range slices.Concat(table.Parents, table.Targets) {
				if from.Table != parent || from.Copy {
					continue
				}
				children := `select t.ctid as row_place, t.* from (` + rows + `) p join public.` + child + ` t on ` + from.On
				statement, err := l.keyStatement(child, children, true)
				if err != nil {
					return err
				}
				changed, err := copyTo(child, statement, identity)
				if err != nil {
					return fmt.Errorf("copy the key of a row of %s to %s: %w", parent, child, err)
				}
				if changed {
					if err := below(child, children, path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	return below(parent, rows, nil)
}

func (l RowSecurityList) fillStatement(name string) (string, error) {
	columns := l.KeyColumns(name)
	home := columns[:1]
	if l.HoldsOwner(name) {
		home = columns[:2]
	}
	unfilled := `num_nonnulls(t.` + strings.Join(home, ", t.") + `) = 0`
	if table := l[name]; table.HasTargets() {
		unfilled += ` or t.` + table.TargetColumn() + ` is null`
	}
	if table := l[name]; name == "search_term_queue" && table.Class == RowSecurityLink && table.EachTarget && table.Reader {
		return searchTermQueueFillStatementSQL(), nil
	}
	return l.keyStatement(name, `select t.ctid as row_place, t.* from public.`+name+` t where `+unfilled, false)
}

func (l RowSecurityList) keyStatement(name, rows string, copying bool) (string, error) {
	keys, err := l.keysOfRow(name, copying)
	if err != nil {
		return "", err
	}
	columns := l.KeyColumns(name)
	assignments := make([]string, len(columns))
	for index, column := range columns {
		assignments[index] = column + ` = stale.key_` + column
	}
	return `
		with stale as materialized (
			select t.row_place, k.*
			from (` + rows + `) t
			cross join lateral (` + keys + `) k
			where t.row_place >= $1::tid and t.row_place < $2::tid
				and (t.` + strings.Join(columns, ", t.") + `) is distinct from (k.key_` + strings.Join(columns, ", k.key_") + `)
		), changed as (
			update public.` + name + ` held set ` + strings.Join(assignments, ", ") + `
			from stale
			where held.ctid = stale.row_place
		)
		select count(*) from stale`, nil
}

func (l RowSecurityList) keysOfRow(name string, copying bool) (string, error) {
	return l.keysOfRowWithCopies(name, copying, true)
}

func (l RowSecurityList) keysOfRowWithCopies(name string, copying, retainCopies bool) (string, error) {
	table := l[name]
	if table.RetainedComment {
		if keys, found := RowSecurityRetainedCommentKeys(name); found {
			return keys, nil
		}
	}
	if name == "search_term_queue" && table.Class == RowSecurityLink && table.EachTarget && table.Reader {
		return searchTermQueueExpectedKeysSQL(), nil
	}
	key := table.KeyColumn()
	holdsOwner := l.HoldsOwner(name)
	var homes []string
	home := func(project, owner, parties, rows, decides, origin string) {
		placement := ""
		if table.Writer {
			placement = ", (" + decides + ")::boolean as writer_decides, (" + origin + ")::text as writer_origin"
		}
		homes = append(homes, fmt.Sprintf(`select %d as place, (%s)::text as project, (%s)::text as owner, (%s)::text[] as parties%s %s`,
			len(homes), project, owner, parties, placement, rows))
	}
	if name == "agent_sessions" {
		home("t.project_key", "'session:' || t.id", "array_remove(array['person:' || t.person], null)", "", "false", "'owner'")
	}
	for _, parent := range table.Parents {
		if !copying && retainCopies && parent.Copy {
			owner, parties := "null::text", "null::text[]"
			filled := "t." + key + " is not null"
			if holdsOwner {
				owner, parties = "t.owner", "t."+table.PartiesColumn()
				filled += " or t.owner is not null"
			}
			home("t."+key, owner, parties, "where "+filled, "t.writer_decides", "t.writer_origin")
		}
		if copying && parent.Copy {
			owner, parties := "null::text", "null::text[]"
			if holdsOwner {
				owner, parties = "t.owner", "t."+table.PartiesColumn()
			}
			home("t."+key, owner, parties, "", "t.writer_decides", "t.writer_origin")
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s takes its project from unknown parent %s", name, parent.Table)
		}
		if above.Unkeyed {
			continue
		}
		project := "p." + above.KeyColumn()
		if parent.Second {
			if above.EachTarget {
				project = "(p." + above.TargetColumn() + ")[1]"
			} else {
				project = "nullif(p." + above.TargetColumn() + ", '')"
			}
		}
		owner, parties := "null::text", "null::text[]"
		if l.HoldsOwner(parent.Table) {
			owner, parties = "p.owner", "p."+above.PartiesColumn()
		}
		home(project, owner, parties, "from public."+parent.Table+" p where "+parent.On, "case when "+project+" is null and "+owner+" is null then null::boolean else false end", "case when "+project+" is null and "+owner+" is null then 'unknown' else 'parent' end")
	}
	if table.Writer {
		if copying {
			home("t."+key, "t.owner", "t."+table.PartiesColumn(), "", "t.writer_decides", "t.writer_origin")
		} else {
			home("writer.project_key", "writer.owner", "writer.parties", "from "+l.writerKeys(name)+" writer", "true", "writer.writer_origin")
		}
	}
	if table.Owner != "" {
		home("null::text", table.Owner, "array(select distinct person from unnest(array[("+table.Owner+")::text]) person where person like 'person:%')", "", "false", "'owner'")
	}
	if len(homes) == 0 {
		home("t."+key, "null::text", "null::text[]", "", "false", "'parent'")
	}
	selected := "home.project as key_" + key
	if holdsOwner {
		parties := "home.parties"
		var inherited []string
		switch name {
		case "messages":
			inherited = append(inherited, "select unnest(parent.parties) as person from public.messages parent where parent.id = t.in_reply_to and parent.project_key is null")
		case "comments":
			for _, parent := range []struct{ table, column string }{{"comments", "reply_to"}, {"asks", "ask_id"}} {
				inherited = append(inherited, "select unnest(parent.parties) as person from public."+parent.table+" parent where parent.id = t."+parent.column+" and parent.project_key is null and exists (select from public.artifacts file where file.id = t.artifact_id and file.session_id is not null)")
			}
		}
		if len(inherited) != 0 {
			parties = "array(select distinct person from (select unnest(home.parties) as person union all " + strings.Join(inherited, " union all ") + ") thread where person like 'person:%' order by person)"
		}
		selected += ", case when home.project is null then home.owner end as key_owner, case when home.project is null then " + parties + " end as key_" + table.PartiesColumn()
	}
	if table.HasTargets() {
		target, err := l.targetOfRow(name, copying)
		if err != nil {
			return "", err
		}
		selected += ", " + target + " as key_" + table.TargetColumn()
		required, parties, err := l.ownerGuard(name, copying)
		if err != nil {
			return "", err
		}
		selected += ", " + required + " as key_target_owner_required, " + parties + " as key_target_parties"
	}
	if table.Reader {
		selected += ", " + l.readerOfRow(name, copying) + " as key_reader_person"
	}
	if table.Writer {
		selected += ", home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin"
	}
	return "select " + selected + ` from (values (0)) one left join lateral (
		select * from (` + strings.Join(homes, " union all ") + `) homes
		order by homes.place, homes.project limit 1) home on true`, nil
}

func (l RowSecurityList) writerKeys(name string) string {
	table := l[name]
	actor := table.WriterActor
	if actor == "" {
		actor = "to_jsonb(t) -> 'author'"
	}
	recipient := "null::text"
	if table.Recipient != "" {
		recipient = table.Recipient
	}
	owner := "null::text"
	if table.Owner != "" {
		owner = table.Owner
	}
	function := "dispatch_writer_keys"
	if name == "session_titles" {
		function = "dispatch_title_writer_keys"
	}
	return "public." + function + "((" + actor + ")::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (" + owner + ")::text, (" + recipient + ")::text)"
}

func (l RowSecurityList) targetRows(name string, copied bool) (string, error) {
	table := l[name]
	var targets []string
	for _, parent := range table.Targets {
		if parent.Copy != copied {
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s takes its second project from unknown parent %s", name, parent.Table)
		}
		if above.Unkeyed {
			continue
		}
		column := "p." + above.KeyColumn()
		if parent.Column != "" {
			column = "p." + parent.Column
		}
		if parent.Second {
			if !above.HasTargets() {
				continue
			}
			column = "p." + above.TargetColumn()
			if above.EachTarget {
				column = "unnest(" + column + ")"
			}
		}
		targets = append(targets, "select "+column+" as project from public."+parent.Table+" p where "+parent.On)
	}
	if len(targets) == 0 {
		return "select null::text as project where false", nil
	}
	return strings.Join(targets, " union all "), nil
}

func (l RowSecurityList) targetOfRow(name string, copying bool) (string, error) {
	table := l[name]
	live, err := l.targetRows(name, false)
	if err != nil {
		return "", err
	}
	copied := "select unnest(t.copied_project_keys) as project"
	if !copying {
		sources, err := l.targetRows(name, true)
		if err != nil {
			return "", err
		}
		copied += " union all select project from (" + sources + ") source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null"
	}
	targets := "(" + live + " union all " + copied + ") targets where targets.project is not null and targets.project <> ''"
	pending := "not (" + l.liveTargetsReady(name) + ") or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (" + l.copiedSourcesReady(name) + "))"
	if known := liveRowSecuritySourcesKnown(name, table, "t"); known != "" {
		pending = "not " + known + " or (" + pending + ")"
	}
	if table.EachTarget {
		return "case when " + pending + " then null::text[] else array(select distinct targets.project from " + targets + " order by targets.project) end", nil
	}
	return "case when " + pending + " then null::text else coalesce((select targets.project from " + targets + " order by targets.project limit 1), '') end", nil
}
