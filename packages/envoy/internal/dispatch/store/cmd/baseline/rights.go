package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const everyRole = "PUBLIC"

type right struct {
	relation, column, grantee, privilege string
	grantable                            bool
}

type rights map[right]bool

func (r right) String() string {
	text := r.privilege
	if r.column != "" {
		text += " (" + r.column + ")"
	}
	if r.grantable {
		text += " WITH GRANT OPTION"
	}
	return text
}

func (held rights) hold(r right) bool {
	withOption := r
	withOption.grantable = true
	return held[r] || held[withOption]
}

func rolesMadeBy(baseline pgmigrate.Migration, declared []guard) []string {
	var roles []string
	for _, g := range declared {
		if version, ok := versionOf(g.file); ok && g.role != "" && coversVersion(baseline, version) {
			roles = append(roles, g.role)
		}
	}
	return roles
}

func openedGrantees(baseline pgmigrate.Migration, declared []guard) []string {
	return append([]string{everyRole}, rolesMadeBy(baseline, declared)...)
}

func openNewObjects(ctx context.Context, databaseURL string, grantees []string) error {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, grantee := range grantees {
		to := everyRole
		if grantee != everyRole {
			to = pgx.Identifier{grantee}.Sanitize()
		}
		for _, objects := range []string{"tables", "sequences"} {
			if _, err := conn.Exec(ctx, "alter default privileges in schema public grant all on "+objects+" to "+to); err != nil {
				return fmt.Errorf("open the new %s to %s: %w", objects, grantee, err)
			}
		}
	}
	return nil
}

func readRights(ctx context.Context, databaseURL string) (rights, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select 'public.' || quote_ident(c.relname), o.part, case when x.grantee = 0 then $2 else pg_get_userbyid(x.grantee)::text end, x.privilege_type, x.is_grantable
		from pg_class c
		cross join lateral (
			select '' as part, coalesce(c.relacl, acldefault((case when c.relkind = 'S' then 's' else 'r' end)::"char", c.relowner)) as acl
			union all
			select quote_ident(a.attname), a.attacl from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		) o
		cross join lateral aclexplode(o.acl) x
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f', 'S')
			and c.relname <> all ($1) and x.grantee <> c.relowner and `+noExtensionMember("'pg_class'::regclass", "c.oid"), runnerTables, everyRole)
	if err != nil {
		return nil, fmt.Errorf("read the rights on the relations: %w", err)
	}
	held := rights{}
	var r right
	if _, err := pgx.ForEachRow(rows, []any{&r.relation, &r.column, &r.grantee, &r.privilege, &r.grantable}, func() error {
		held[r] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the rights on the relations: %w", err)
	}
	return held, nil
}

func compareRights(ctx context.Context, log io.Writer, files, made string, baseline pgmigrate.Migration, opened []string) ([]finding, error) {
	began := time.Now()
	ofFiles, err := readRights(ctx, files)
	if err != nil {
		return nil, fmt.Errorf("read the rights in A2: %w", err)
	}
	ofBaseline, err := readRights(ctx, made)
	if err != nil {
		return nil, fmt.Errorf("read the rights in B2: %w", err)
	}
	type holder struct{ grantee, relation string }
	tooMany, tooFew := map[holder][]string{}, map[holder][]string{}
	for r := range ofBaseline {
		if !ofFiles.hold(r) {
			of := holder{r.grantee, r.relation}
			tooMany[of] = append(tooMany[of], r.String())
		}
	}
	for r := range ofFiles {
		byDefault := r.column == "" && !r.grantable && slices.Contains(opened, r.grantee)
		if !ofBaseline.hold(r) && !byDefault {
			of := holder{r.grantee, r.relation}
			tooFew[of] = append(tooFew[of], r.String())
		}
	}
	differing := map[string][]string{}
	for _, side := range []struct {
		held map[holder][]string
		text string
	}{
		{tooMany, "the baseline leaves %s on %s, which the files take away"},
		{tooFew, "the files give %s on %s, which the baseline does not give"},
	} {
		for of, held := range side.held {
			slices.Sort(held)
			differing[of.grantee] = append(differing[of.grantee], fmt.Sprintf(side.text, strings.Join(held, ", "), of.relation))
		}
	}
	var findings []finding
	for _, grantee := range slices.Sorted(maps.Keys(differing)) {
		for _, text := range capped(grantee, slices.Sorted(slices.Values(differing[grantee]))) {
			findings = append(findings, finding{"rights", text})
		}
	}
	_, _ = fmt.Fprintf(log, "rights: %s: compared the %d rights that the files leave with the %d that the baseline leaves, where new tables and sequences are open to %s, in %s\n",
		baseline.Name, len(ofFiles), len(ofBaseline), strings.Join(opened, ", "), time.Since(began).Round(time.Millisecond))
	return findings, nil
}
