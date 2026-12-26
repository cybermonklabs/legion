package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type readDumpProjection struct {
	Relation        string           `json:"relation"`
	Root            string           `json:"canonical_root"`
	Kind            string           `json:"relation_kind"`
	Columns         []string         `json:"columns"`
	Types           []string         `json:"types"`
	ExcludedColumns []string         `json:"excluded_credential_columns,omitempty"`
	StoredColumns   []string         `json:"stored_export_columns"`
	ExportMethod    string           `json:"deployment_export_method"`
	OwnerRows       int64            `json:"owner_rows"`
	HiddenRows      int64            `json:"hidden_from_read_login"`
	PhysicalRows    map[string]int64 `json:"physical_rows"`
}

type readDumpComparison struct {
	Relation    string `json:"relation"`
	OwnerRows   int    `json:"owner_rows"`
	DumpRows    int    `json:"dump_rows"`
	MissingRows int    `json:"missing_rows"`
	ExtraRows   int    `json:"extra_rows"`
	OwnerSHA256 string `json:"owner_export_sha256"`
	DumpSHA256  string `json:"dump_export_sha256"`
	SQLState    string `json:"dump_sqlstate,omitempty"`
	Error       string `json:"error,omitempty"`
}

type readDumpMismatch struct {
	Relation string
	Missing  int
	Extra    int
	Cause    error
}

func (e *readDumpMismatch) Error() string {
	return fmt.Sprintf("whole dump differs on public.%s: missing=%d extra=%d export_error=%v", e.Relation, e.Missing, e.Extra, e.Cause)
}

func (e *readDumpMismatch) Unwrap() error { return e.Cause }

func TestReadLoginWholeDumpCandidate(t *testing.T) {
	proof := newReadCandidate(t)
	proof.seedWholeDatabase()
	proof.runGrants("whole-dump-candidate-grants")
	proof.createRuntimePartitions()
	proof.openLogins()
	proof.checkEntirelyHiddenFixture()
	proof.seedPublicBoundary()
	proof.checkBoundary()
	proof.checkRawColumns()
	projections := proof.dumpProjections()
	proof.checkDumpComparator()
	proof.requireDumpMembership(false)
	if err := proof.compareDump("limited-membership-removed", projections); err != nil {
		t.Fatal(err)
	}
	proof.checkWholeEvents("limited-membership-removed")
	proof.exec(proof.admin, "retain stale dump limited-policy membership", `grant dispatch_row_limited to "dump@example.iam" with admin false,inherit true,set false`)
	proof.requireDumpMembership(true)
	if err := proof.compareDump("limited-membership-retained", projections); err != nil {
		t.Fatal(err)
	}
	proof.checkWholeEvents("limited-membership-retained")
	proof.checkDumpPolicyControl(projections)
	proof.checkMissingDumpGrantControl(projections)
	proof.exec(proof.admin, "remove stale dump limited-policy membership", `revoke dispatch_row_limited from "dump@example.iam"`)
	proof.requireDumpMembership(false)
	if err := proof.compareDump("final-restored-export", projections); err != nil {
		t.Fatal(err)
	}
	proof.checkWholeEvents("final-restored-export")
	proof.writeJSON("whole-dump-result.json", map[string]any{"inputs": proof.input, "projections": projections, "membership_removed": true, "membership_retained": true, "non_events_restrictive_policy_control": "issues", "missing_select_control": "issues", "runtime_partition": textTreePartitionName(candidateRuntimeTreeVersion)})
}

func candidateProjection(columns []string) string {
	quoted := make([]string, len(columns))
	for i, column := range columns {
		quoted[i] = pgx.Identifier{column}.Sanitize()
	}
	return strings.Join(quoted, ",")
}

func candidateCopy(ctx context.Context, conn *pgx.Conn, query string) ([]byte, error) {
	var out bytes.Buffer
	_, err := conn.PgConn().CopyTo(ctx, &out, "copy ("+query+") to stdout with (format text)")
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func candidateCopyRows(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	rows := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	sort.Strings(rows)
	return rows
}

func candidateMultisetDifference(owner, dumped []string) (missing, extra int) {
	left, right := 0, 0
	for left < len(owner) && right < len(dumped) {
		switch {
		case owner[left] == dumped[right]:
			left++
			right++
		case owner[left] < dumped[right]:
			missing++
			left++
		default:
			extra++
			right++
		}
	}
	return missing + len(owner) - left, extra + len(dumped) - right
}

func (p *readCandidate) dumpProjections() []readDumpProjection {
	p.t.Helper()
	rows, err := p.owner.Query(p.ctx, `select distinct c.relname::text from pg_catalog.pg_policy policy
		join pg_catalog.pg_class c on c.oid=policy.polrelid join pg_catalog.pg_namespace n on n.oid=c.relnamespace
		where n.nspname='public' and c.relkind in ('r','p') order by 1`)
	if err != nil {
		p.t.Fatal(err)
	}
	policied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.t.Fatal(err)
	}
	if len(policied) == 0 {
		p.t.Fatal("whole-dump pg_policy census is empty")
	}
	catalog := map[string]readCandidateRelation{}
	for _, relation := range p.relations {
		catalog[relation.Name] = relation
	}
	var projections []readDumpProjection
	for _, name := range policied {
		relation, known := catalog[name]
		if !known || relation.Kind == "v" {
			p.t.Fatalf("policied relation %s is absent from canonical full fixture census", name)
		}
		projection := readDumpProjection{Relation: name, Root: relation.Root, Kind: relation.Kind, PhysicalRows: map[string]int64{}}
		for i, column := range relation.Columns {
			if slices.Contains(p.input.Exclusions, name+"."+column) || slices.Contains(p.input.Exclusions, relation.Root+"."+column) {
				projection.ExcludedColumns = append(projection.ExcludedColumns, column)
				continue
			}
			projection.Columns = append(projection.Columns, column)
			projection.Types = append(projection.Types, relation.Types[i])
		}
		var generated []string
		if err := p.owner.QueryRow(p.ctx, `select array(select attname::text from pg_catalog.pg_attribute where attrelid=$1::regclass and attnum>0 and not attisdropped and attgenerated<>'')`, pgx.Identifier{"public", name}.Sanitize()).Scan(&generated); err != nil {
			p.t.Fatal(err)
		}
		for _, column := range projection.Columns {
			if !slices.Contains(generated, column) {
				projection.StoredColumns = append(projection.StoredColumns, column)
			}
		}
		projection.ExportMethod = "pg_dump plus lossless all-column COPY"
		if len(projection.ExcludedColumns) != 0 {
			projection.ExportMethod = "credential-table projection COPY used by deployment"
		}
		if len(projection.Columns) == 0 {
			p.t.Fatalf("actual credential exclusions leave public.%s no export columns", name)
		}
		if err := p.owner.QueryRow(p.ctx, "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()).Scan(&projection.OwnerRows); err != nil {
			p.t.Fatal(err)
		}
		if projection.OwnerRows == 0 {
			p.t.Errorf("whole-dump fixture has no actual valid row in policied relation %s", name)
		}
		readerRows, readErr := p.readerCount(name)
		if ReadSQLState(readErr).Is("42501") {
			readerRows = 0
		} else if readErr != nil {
			p.t.Fatalf("count hidden fixture rows in %s: %v", name, readErr)
		}
		projection.HiddenRows = projection.OwnerRows - readerRows
		if RowSecurityClasses[relation.Root].Class != RowSecurityNone && projection.HiddenRows <= 0 {
			p.t.Errorf("policied relation %s has no actual hidden-from-read-login fixture row", name)
		}
		physical, err := p.owner.Query(p.ctx, "select n.nspname::text,c.relname::text,count(*) from "+pgx.Identifier{"public", name}.Sanitize()+" t join pg_catalog.pg_class c on c.oid=t.tableoid join pg_catalog.pg_namespace n on n.oid=c.relnamespace group by n.nspname,c.relname order by n.nspname,c.relname")
		if err != nil {
			p.t.Fatal(err)
		}
		var physicalCount int64
		for physical.Next() {
			var schema, leaf string
			var count int64
			if err := physical.Scan(&schema, &leaf, &count); err != nil {
				physical.Close()
				p.t.Fatal(err)
			}
			if schema != "public" {
				physical.Close()
				p.t.Fatalf("fixture row for %s belongs to uncensused schema %s", name, schema)
			}
			if _, known := catalog[leaf]; !known || !slices.Contains(policied, leaf) {
				physical.Close()
				p.t.Fatalf("fixture row read through %s physically belongs to uncensused/unpolicied leaf %s", name, leaf)
			}
			projection.PhysicalRows[leaf] = count
			physicalCount += count
		}
		if err := physical.Err(); err != nil {
			p.t.Fatal(err)
		}
		physical.Close()
		if physicalCount != projection.OwnerRows {
			p.t.Fatalf("physical fixture accounting on %s totals %d rows, want %d", name, physicalCount, projection.OwnerRows)
		}
		projections = append(projections, projection)
	}
	for _, relation := range p.relations {
		if relation.Kind != "v" && !slices.Contains(policied, relation.Name) {
			p.t.Errorf("canonical relation %s is not in the full pg_policy dump census", relation.Name)
		}
	}
	if !slices.Contains(policied, textTreePartitionName(candidateRuntimeTreeVersion)) {
		p.t.Fatal("whole dump omitted normal-path runtime partition")
	}
	p.writeJSON("whole-dump-projections.json", projections)
	if p.t.Failed() {
		p.t.Fatal("whole-dump fixture coverage is incomplete")
	}
	return projections
}

func (p *readCandidate) requireDumpMembership(want bool) {
	p.t.Helper()
	p.assertLogin(p.dump, candidateDumpLogin)
	var limited bool
	if err := p.dump.QueryRow(p.ctx, `select pg_catalog.pg_has_role(current_user,'dispatch_row_limited','USAGE')`).Scan(&limited); err != nil {
		p.t.Fatal(err)
	}
	if limited != want {
		p.t.Fatalf("actual dump login limited membership=%t, want %t", limited, want)
	}
}

func (p *readCandidate) compareDump(label string, projections []readDumpProjection) error {
	ownerTx, err := p.owner.BeginTx(p.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = ownerTx.Rollback(context.Background()) }()
	var snapshot string
	if err := ownerTx.QueryRow(p.ctx, `select pg_catalog.pg_export_snapshot()`).Scan(&snapshot); err != nil {
		return err
	}
	dumpTx, err := p.dump.BeginTx(p.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = dumpTx.Rollback(context.Background()) }()
	if _, err := dumpTx.Exec(p.ctx, "set transaction snapshot '"+strings.ReplaceAll(snapshot, "'", "''")+"'"); err != nil {
		return err
	}
	for _, tx := range []pgx.Tx{ownerTx, dumpTx} {
		if _, err := tx.Exec(p.ctx, `set local timezone='UTC';set local datestyle='ISO, YMD';set local intervalstyle='postgres';set local extra_float_digits=3;set local bytea_output='hex';set local row_security=on`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
	}
	var comparisons []readDumpComparison
	var differences []error
	for _, projection := range projections {
		query := "select " + candidateProjection(projection.Columns) + " from " + pgx.Identifier{"public", projection.Relation}.Sanitize()
		ownerData, err := candidateCopy(p.ctx, p.owner, query)
		if err != nil {
			return fmt.Errorf("owner export public.%s: %w", projection.Relation, err)
		}
		ownerRows := candidateCopyRows(ownerData)
		if len(ownerRows) == 0 {
			return fmt.Errorf("owner export public.%s is empty", projection.Relation)
		}
		comparison := readDumpComparison{Relation: projection.Relation, OwnerRows: len(ownerRows)}
		ownerSum := sha256.Sum256([]byte(strings.Join(ownerRows, "\n") + "\n"))
		comparison.OwnerSHA256 = hex.EncodeToString(ownerSum[:])
		p.writeArtifact(label+"-"+projection.Relation+"-owner.copy", ownerData)
		dumped, err := candidateCopy(p.ctx, p.dump, query)
		if err != nil {
			comparison.SQLState, comparison.Error = sqlStateForReadProof(err), err.Error()
			comparisons = append(comparisons, comparison)
			differences = append(differences, &readDumpMismatch{Relation: projection.Relation, Cause: err})
			break
		}
		dumpRows := candidateCopyRows(dumped)
		comparison.DumpRows = len(dumpRows)
		comparison.MissingRows, comparison.ExtraRows = candidateMultisetDifference(ownerRows, dumpRows)
		dumpSum := sha256.Sum256([]byte(strings.Join(dumpRows, "\n") + "\n"))
		comparison.DumpSHA256 = hex.EncodeToString(dumpSum[:])
		p.writeArtifact(label+"-"+projection.Relation+"-dump.copy", dumped)
		if len(projection.ExcludedColumns) == 0 {
			storedQuery := "select " + candidateProjection(projection.StoredColumns) + " from " + pgx.Identifier{"public", projection.Relation}.Sanitize()
			storedOwner, err := candidateCopy(p.ctx, p.owner, storedQuery)
			if err != nil {
				return err
			}
			exported, err := p.dumpTable(snapshot, p.dumpURL, label, projection)
			if err != nil {
				differences = append(differences, &readDumpMismatch{Relation: projection.Relation, Cause: err})
			} else {
				missing, extra := candidateMultisetDifference(candidateCopyRows(storedOwner), candidateCopyRows(exported))
				if missing != 0 || extra != 0 {
					differences = append(differences, &readDumpMismatch{Relation: projection.Relation, Missing: missing, Extra: extra})
				}
			}
		}
		comparisons = append(comparisons, comparison)
		if comparison.MissingRows != 0 || comparison.ExtraRows != 0 {
			differences = append(differences, &readDumpMismatch{Relation: projection.Relation, Missing: comparison.MissingRows, Extra: comparison.ExtraRows})
		}
	}
	p.writeJSON(label+"-comparison.json", map[string]any{"snapshot": snapshot, "relations": comparisons})
	return errors.Join(differences...)
}

func (p *readCandidate) checkWholeEvents(label string) {
	p.t.Helper()
	rows, err := p.dump.Query(p.ctx, `select id,actor,payload from public.events where id=any($1::bigint[]) order by id`, []int64{p.publicEvent, p.privateEvent, p.projectlessEvent, p.hiddenLinkEvent, p.publicSessionEvent})
	if err != nil {
		p.t.Fatal(err)
	}
	type event struct {
		ID      int64          `json:"id"`
		Actor   map[string]any `json:"actor"`
		Payload map[string]any `json:"payload"`
	}
	var events []event
	for rows.Next() {
		var row event
		if err := rows.Scan(&row.ID, &row.Actor, &row.Payload); err != nil {
			rows.Close()
			p.t.Fatal(err)
		}
		events = append(events, row)
	}
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	rows.Close()
	if len(events) != 5 {
		p.t.Fatalf("whole events export contains %d boundary events, want all 5", len(events))
	}
	for _, row := range events {
		if row.ID == p.publicEvent || row.ID == p.privateEvent {
			if row.Actor["id"] != "reader-hidden-session" {
				p.t.Errorf("dump masked hidden actor on event %d: %v", row.ID, row.Actor)
			}
		}
		if row.Payload["session"] != "reader-hidden-session" {
			p.t.Errorf("dump lost whole payload on event %d: %v", row.ID, row.Payload)
		}
	}
	p.writeJSON(label+"-whole-events.json", events)
}

func (p *readCandidate) checkDumpComparator() {
	p.t.Helper()
	query := `select * from (values
		('2026-12-25 23:59:59.123456+00'::timestamptz,12345678901234567890.12345678901234567890::numeric,'Infinity'::float8,'-infinity'::timestamp,E'a\nb\tc'::text,decode('000a09ff','hex'),null::text,E'\\N'::text),
		('2026-12-25 23:59:59.123456+00'::timestamptz,12345678901234567890.12345678901234567890::numeric,'Infinity'::float8,'-infinity'::timestamp,E'a\nb\tc'::text,decode('000a09ff','hex'),null::text,E'\\N'::text)
	) exact_rows(at,amount,ratio,old_at,words,data,absent,literal_null)`
	for _, conn := range []*pgx.Conn{p.owner, p.dump} {
		p.exec(conn, "set identical lossless export settings", `set timezone='UTC';set datestyle='ISO, YMD';set intervalstyle='postgres';set extra_float_digits=3;set bytea_output='hex'`)
	}
	owner, err := candidateCopy(p.ctx, p.owner, query)
	if err != nil {
		p.t.Fatal(err)
	}
	dumped, err := candidateCopy(p.ctx, p.dump, query)
	if err != nil {
		p.t.Fatal(err)
	}
	left, right := candidateCopyRows(owner), candidateCopyRows(dumped)
	if len(left) != 2 || len(right) != 2 || left[0] != left[1] {
		p.t.Fatal("actual export comparator fixture lost a duplicate row")
	}
	if missing, extra := candidateMultisetDifference(left, right); missing != 0 || extra != 0 {
		p.t.Fatalf("equal exact exports differ: missing=%d extra=%d", missing, extra)
	}
	if missing, extra := candidateMultisetDifference(left, right[:1]); missing != 1 || extra != 0 {
		p.t.Fatalf("missing duplicate row is not detected: missing=%d extra=%d", missing, extra)
	}
	changed := slices.Clone(right)
	changed[0] = strings.Replace(changed[0], ".123456", ".123455", 1)
	sort.Strings(changed)
	if missing, extra := candidateMultisetDifference(left, changed); missing != 1 || extra != 1 {
		p.t.Fatalf("one-microsecond type-precise change is not detected: missing=%d extra=%d", missing, extra)
	}
	p.writeArtifact("comparator-exact-duplicate-rows.copy", owner)
}

func (p *readCandidate) checkDumpPolicyControl(projections []readDumpProjection) {
	p.t.Helper()
	var selected *readDumpProjection
	for i := range projections {
		if projections[i].Relation == "issues" {
			selected = &projections[i]
			break
		}
	}
	if selected == nil || selected.HiddenRows <= 0 {
		p.t.Fatal("non-events restrictive-dump control requires actual hidden issues rows")
	}
	p.requireDumpMembership(true)
	var actual string
	if err := p.owner.QueryRow(p.ctx, `select pg_catalog.pg_get_expr(polqual,polrelid,false) from pg_catalog.pg_policy where polrelid='public.issues'::regclass and polname=$1 and not polpermissive`, readLoginPolicy).Scan(&actual); err != nil {
		p.t.Fatal(err)
	}
	trustedDump := regexp.MustCompile(`pg_has_role\(CURRENT_USER,\s*'dispatch_dump_reader'::name,\s*'USAGE'::text\)`)
	withoutDump := trustedDump.ReplaceAllString(actual, "false")
	if withoutDump == actual {
		p.t.Fatalf("issues restrictive policy %s lacks its trusted-dump branch: %s", readLoginPolicy, actual)
	}
	p.exec(p.owner, "remove non-events restrictive trusted-dump branch", "alter policy "+pgx.Identifier{readLoginPolicy}.Sanitize()+" on public.issues using ("+withoutDump+")")
	comparison := p.compareDump("control-non-events-trusted-dump-removed", []readDumpProjection{*selected})
	p.exec(p.owner, "restore actual non-events restrictive policy", "alter policy "+pgx.Identifier{readLoginPolicy}.Sanitize()+" on public.issues using ("+actual+")")
	var mismatch *readDumpMismatch
	if !errors.As(comparison, &mismatch) || mismatch.Relation != "issues" || mismatch.Missing == 0 || mismatch.Cause != nil {
		p.t.Fatalf("removing restrictive trusted-dump branch did not detect filtered issues export: %v", comparison)
	}
	if err := p.compareDump("restored-non-events-trusted-dump", []readDumpProjection{*selected}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *readCandidate) checkMissingDumpGrantControl(projections []readDumpProjection) {
	p.t.Helper()
	var selected *readDumpProjection
	for i := range projections {
		if projections[i].Relation == "issues" {
			selected = &projections[i]
			break
		}
	}
	if selected == nil {
		p.t.Fatal("missing-select control requires issues in owner-derived export projection")
	}
	var tableGrant bool
	if err := p.owner.QueryRow(p.ctx, `select pg_catalog.has_table_privilege('dispatch_dump_reader','public.issues','SELECT')`).Scan(&tableGrant); err != nil || !tableGrant {
		p.t.Fatalf("actual grants executor did not grant expected complete issues export: %v", err)
	}
	p.exec(p.owner, "remove a required dump SELECT grant", `revoke select on public.issues from dispatch_dump_reader`)
	comparison := p.compareDump("control-missing-dump-select", []readDumpProjection{*selected})
	p.exec(p.owner, "restore actual dump SELECT grant", `grant select on public.issues to dispatch_dump_reader`)
	var mismatch *readDumpMismatch
	if !errors.As(comparison, &mismatch) || mismatch.Relation != "issues" || sqlStateForReadProof(mismatch.Cause) != "42501" {
		p.t.Fatalf("missing SELECT grant shrank the projection or escaped the dump assertion: %v", comparison)
	}
	if err := p.compareDump("restored-dump-select", []readDumpProjection{*selected}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *readCandidate) dumpTable(snapshot, loginURL, label string, projection readDumpProjection) ([]byte, error) {
	name, columns := projection.Relation, projection.StoredColumns
	if len(columns) == 0 {
		return nil, fmt.Errorf("empty owner-derived projection on %s", name)
	}
	u, err := url.Parse(loginURL)
	if err != nil {
		return nil, err
	}
	password, _ := u.User.Password()
	login := u.User.Username()
	u.User = url.User(login)
	query := u.Query()
	query.Del("search_path")
	u.RawQuery = query.Encode()
	private := p.t.TempDir()
	passfile := filepath.Join(private, "pgpass")
	escape := func(s string) string { return strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(s) }
	line := strings.Join([]string{escape(u.Hostname()), escape(u.Port()), escape(strings.TrimPrefix(u.Path, "/")), escape(login), escape(password)}, ":") + "\n"
	if err := os.WriteFile(passfile, []byte(line), 0o600); err != nil {
		return nil, err
	}
	tableOption := "--table="
	if projection.Kind == "p" {
		tableOption = "--table-and-children="
	}
	command := exec.CommandContext(p.ctx, "pg_dump", "--dbname="+u.String(), "--snapshot="+snapshot, "--data-only", "--no-owner", "--no-privileges", "--no-large-objects", "--enable-row-security", tableOption+pgx.Identifier{"public", name}.Sanitize())
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + private, "PGPASSFILE=" + passfile, "PGOPTIONS=-c timezone=UTC -c datestyle=ISO,YMD -c intervalstyle=postgres -c extra_float_digits=3 -c bytea_output=hex"}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	p.writeArtifact(label+"-"+name+"-pg_dump.sql", stdout.Bytes())
	p.writeArtifact(label+"-"+name+"-pg_dump.stderr", stderr.Bytes())
	if err != nil {
		return nil, fmt.Errorf("pg_dump %s: %w: %s", name, err, stderr.String())
	}
	lines := strings.Split(stdout.String(), "\n")
	included := map[string]bool{name: true}
	if projection.Kind == "p" {
		for _, relation := range p.relations {
			if relation.Root == projection.Root {
				included[relation.Name] = true
			}
		}
	}
	found := false
	seen := map[string]bool{}
	var data strings.Builder
	for i, line := range lines {
		blockName := ""
		for relation := range included {
			if strings.HasPrefix(line, "COPY "+pgx.Identifier{"public", relation}.Sanitize()+" (") || strings.HasPrefix(line, "COPY public."+relation+" (") {
				blockName = relation
				break
			}
		}
		if blockName == "" {
			continue
		}
		if seen[blockName] {
			return nil, fmt.Errorf("pg_dump repeats COPY data for %s", blockName)
		}
		seen[blockName] = true
		open := strings.Index(line, " (")
		if open < 0 || !strings.HasSuffix(line, ") FROM stdin;") {
			return nil, fmt.Errorf("unexpected pg_dump COPY header on %s", name)
		}
		header := strings.TrimSuffix(line[open+2:], ") FROM stdin;")
		actual := strings.Split(header, ", ")
		if len(actual) != len(columns) {
			return nil, fmt.Errorf("pg_dump %s projection has %d columns, independent owner projection has %d", name, len(actual), len(columns))
		}
		for j, column := range actual {
			if column != columns[j] && column != (pgx.Identifier{columns[j]}.Sanitize()) {
				return nil, fmt.Errorf("pg_dump %s column %d=%s, owner projection=%s", name, j, column, columns[j])
			}
		}
		ended := false
		for _, row := range lines[i+1:] {
			if row == `\.` {
				ended = true
				break
			}
			data.WriteString(row)
			data.WriteByte('\n')
		}
		if !ended {
			return nil, fmt.Errorf("pg_dump %s COPY block did not end", name)
		}
		found = true
	}
	if !found {
		return nil, fmt.Errorf("pg_dump %s has no actual COPY export", name)
	}
	return []byte(data.String()), nil
}
