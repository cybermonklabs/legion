package main

import (
	"context"
	"errors"
	"fmt"
	"go/version"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

const contractFloor = "30.11.0"

var contractTag = regexp.MustCompile(`^legion-envoy-v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))$`)

func migrationsAddedTo(base, head []pgmigrate.Migration) []pgmigrate.Migration {
	versions := make(map[int]bool, len(base))
	for _, migration := range base {
		versions[migration.Version] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if !versions[migration.Version] {
			added = append(added, migration)
		}
	}
	return added
}

type addedMigrations struct {
	// passed are the judged files the check passed, and admitted the files of a pull request opened
	// before the lint, which it runs and does not judge.
	passed, tags, admitted []string
	refusals               []error
	// records are the refusals of the head's records and owner files against the database the added
	// files left (checkRecords).
	records []error
	// err is why the check could not be taken.
	err error
}

// addedFile is one added migration: its owner and contract tags, as its comments give them, its
// parse, and why it is refused, where it is.
type addedFile struct {
	path      string
	migration pgmigrate.Migration
	admitted  bool
	owner     string
	tags      []string
	parsed    *pg.ParseResult
	err       error
}

// checkAddedMigrations judges migrations, the files the head adds over the base, in version order.
// It reads each file's owner line and contract lines, and, where a file is judged, runs the files on
// a scratch database of the server scratch names: a copy of the base's set, baseSet, each object of
// it marked with its owner (markBase). Each judged file runs on its own connection, in the
// transaction mode of its first line, one statement at a time: a later file sees what an earlier one
// made. A file of admitted, a pull request's opened before the lint, runs in its place unjudged.
// functions are the functions baselines of the base and the head (functionBaselines).
func checkAddedMigrations(ctx context.Context, dir string, baseSet, migrations []pgmigrate.Migration, base, head *tables.Set, functions functionBaselines, admitted map[string]bool) addedMigrations {
	var result addedMigrations
	files := make([]addedFile, len(migrations))
	definitions := make([]map[string]bool, len(migrations))
	judged := false
	for i, migration := range migrations {
		f := &files[i]
		f.path, f.migration = path.Join(dir, migration.Name), migration
		f.admitted = admitted[f.path]
		definitions[i] = map[string]bool{}
		parsed, parseErr := pgquery.Parse(migration.SQL)
		if parseErr == nil {
			f.parsed = parsed
			addDefinedFunctions(definitions[i], parsed, migration.SQL)
		}
		if f.admitted {
			f.tags, f.err = readContracts(migration.SQL)
			continue
		}
		if f.owner, f.err = ownerLine(migration, head); f.err == nil {
			f.tags, f.err = readContracts(migration.SQL)
		}
		if f.err == nil && parseErr != nil {
			f.err = fmt.Errorf("parse SQL: %w", parseErr)
		}
		judged = judged || f.err == nil
	}
	if judged {
		if result.records, result.err = runAddedFiles(ctx, files, definitions, baseSet, base, head, functions); result.err != nil {
			return result
		}
	}
	for _, f := range files {
		switch {
		case f.err != nil:
			result.refusals = append(result.refusals, fmt.Errorf("%s: %w", f.path, f.err))
			continue
		case f.admitted:
			result.admitted = append(result.admitted, f.path)
		default:
			result.passed = append(result.passed, f.path)
		}
		result.tags = append(result.tags, f.tags...)
	}
	slices.Sort(result.tags)
	result.tags = slices.Compact(result.tags)
	return result
}

// functionBaselines are the functions baselines (baseline/functions.txt) of the base and of the
// head: each lists, for a function, the tables of other owners it writes that a change recorded as
// known.
type functionBaselines struct{ base, head tables.Baseline }

// known is the tables of other owners that both baselines list for the function r, which the body
// of r, as the function of another owner's trigger, may write (readTrigger). A line of the head's
// alone admits nothing, so a pull request cannot add a line and admit its own file's write.
func (b functionBaselines) known(r routine) []string {
	if r.name.schema != "public" {
		return nil
	}
	key := tables.BaselineKey{Rule: "owner", Holder: tables.Holder{Kind: "function", Name: r.name.name}}
	var writes []string
	for _, table := range b.head[key].Writes {
		if slices.Contains(b.base[key].Writes, table) {
			writes = append(writes, table)
		}
	}
	return writes
}

// ownerLine reads a file's owner: line 1, or line 2 after the non-transactional marker, is
// -- owner: <owner ID>, and head has an owner file of that ID.
func ownerLine(migration pgmigrate.Migration, head *tables.Set) (string, error) {
	header, line := migration.SQL, 1
	if migration.NonTransactional {
		_, header, _ = strings.Cut(header, "\n")
		line++
	}
	header, _, _ = strings.Cut(header, "\n")
	owner, ok := strings.CutPrefix(strings.TrimSuffix(header, "\r"), "-- owner: ")
	if !ok || owner == "" {
		return "", fmt.Errorf("line %d must be -- owner: <owner ID>", line)
	}
	if _, known := head.Owners[owner]; !known {
		return "", fmt.Errorf("line %d names unknown owner %q", line, owner)
	}
	return owner, nil
}

// runAddedFiles runs files on a run of the scratch server: it copies the template of baseSet, marks
// its objects, runs each file that no refusal stopped before it ran, in version order, sets each
// one's refusal, and checks the head's records against what they left. definitions holds the names
// of the public functions each file defines, and functions the functions baselines of the base and
// the head. An error is why the check could not be taken; the run's database and roles are dropped
// in any case.
func runAddedFiles(ctx context.Context, files []addedFile, definitions []map[string]bool, baseSet []pgmigrate.Migration, base, head *tables.Set, functions functionBaselines) (records []error, err error) {
	template, err := scratch.template(ctx, baseSet)
	if err != nil {
		return nil, fmt.Errorf("make the scratch database's template: %w", err)
	}
	run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(head.Owners)))
	if err != nil {
		return nil, fmt.Errorf("make the scratch database: %w", err)
	}
	defer func() {
		if closeErr := run.close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("drop the scratch database: %w", closeErr))
		}
	}()
	if err := run.markBase(ctx, base, head); err != nil {
		return nil, fmt.Errorf("mark the base's objects: %w", err)
	}
	if err := run.giveExecutionRoles(ctx, functions); err != nil {
		return nil, fmt.Errorf("give the baseline's functions their execution roles: %w", err)
	}
	created := map[ownerObject]bool{}
	for i := range files {
		f := &files[i]
		switch {
		case f.err != nil:
		case f.admitted:
			f.err = run.runAdmitted(ctx, f.migration, head, created)
		default:
			later := map[string]bool{}
			for _, defined := range definitions[i+1:] {
				maps.Copy(later, defined)
			}
			f.err = run.judge(ctx, *f, func(s *session) fileRules {
				return &writeReader{owner: f.owner, baseSet: base, headSet: head, catalog: s, functions: functions, later: later, report: ruleError}
			})
		}
	}
	return run.checkRecords(ctx, head, created)
}

// fileRules are the rules a judged file runs under (writeReader): statement judges one statement
// before it runs and answers the changes of the backstop's rows that it attributed to the file's
// owner, and end judges what the file's end reads.
type fileRules interface {
	statement(stmt *pg.RawStmt, sql string) (attributed map[string]bool, err error)
	end() error
}

// judge runs a judged file on its own connection, logged in as its owner's role, under the rules
// that rules makes for the file's session: before each statement the rules read what it changes, the
// statement runs, each object it created takes its mark and each trigger function it created its
// owner's rights (definers), and the backstop refuses each change to an object of another owner that
// no rule attributed to the file's owner. An error PostgreSQL raises refuses the file, a refused
// privilege in the check's words (session.postgresRefusal). A statement that changes an owner alone
// does not run, so the marks stay the records', and an ALTER TABLE that changes the owner among other
// subcommands runs without them (withoutOwnerChanges). A statement the role may run only with a
// superuser's rights, and that runs no stored code, runs through the run's token (tokenStatement); a
// change of a function an execution role owns runs as the file's role on the function lent to it
// (lentFunctions).
func (r *scratchRun) judge(ctx context.Context, f addedFile, rules func(*session) fileRules) (err error) {
	return r.judgeAs(ctx, f, f.owner, rules)
}

// judgeAs is judge with the file's session logged in as login's role, "" for the server's superuser,
// which the backstop's tests take so that the backstop alone judges a change PostgreSQL would refuse
// the owner's role.
func (r *scratchRun) judgeAs(ctx context.Context, f addedFile, login string, rules func(*session) fileRules) (err error) {
	s, err := r.openSession(ctx, f.migration.NonTransactional, login)
	if err != nil {
		return err
	}
	defer func() { err = finishSession(s, err) }()
	judged := rules(s)
	before, err := s.snapshot()
	if err != nil {
		return err
	}
	for i, stmt := range f.parsed.Stmts {
		attributed, err := judged.statement(stmt, f.migration.SQL)
		if err != nil {
			return err
		}
		skip, mixed := ownerChange(stmt)
		if skip {
			continue
		}
		source := statementSource(stmt, f.migration.SQL)
		if mixed != nil {
			if source, err = withoutOwnerChanges(mixed); err != nil {
				return err
			}
		}
		token, err := s.tokenStatement(stmt)
		if err != nil {
			return err
		}
		lent, err := s.lentFunctions(stmt)
		if err != nil {
			return err
		}
		if err := s.lend(lent); err != nil {
			return err
		}
		err = s.inSavepoint(func() error {
			if token {
				return s.runToken(source)
			}
			return s.exec(source)
		})
		if err != nil {
			return s.postgresRefusal(i+1, err)
		}
		if err := s.giveBack(lent); err != nil {
			return err
		}
		after, err := s.snapshot()
		if err != nil {
			return err
		}
		found := changes(before, after)
		objects, err := s.createdObjects(found)
		if err != nil {
			return err
		}
		marked, err := s.mark(objects, func(markableObject) string { return f.owner })
		if err != nil {
			return err
		}
		if functions := addedOIDs(found, "pg_proc"); len(functions) > 0 {
			defined, err := s.definers(functions)
			if err != nil {
				return err
			}
			marked = marked || defined
		}
		if marked {
			if after, err = s.snapshot(); err != nil {
				return err
			}
		}
		if err := s.backstop(i+1, found, f.owner, attributed); err != nil {
			return err
		}
		before = after
	}
	return judged.end()
}

// ownerChange reports whether stmt changes an owner alone, as ALTER … OWNER TO does, so it does not
// run, or an ALTER TABLE that changes an owner among other subcommands, which runs and then gives
// its relation its mark back.
func ownerChange(stmt *pg.RawStmt) (alone bool, mixed *pg.AlterTableStmt) {
	switch n := stmt.Stmt.Node.(type) {
	case *pg.Node_AlterOwnerStmt:
		return true, nil
	case *pg.Node_AlterTableStmt:
		owners := 0
		for _, cmd := range n.AlterTableStmt.Cmds {
			if cmd.GetAlterTableCmd().GetSubtype() == pg.AlterTableType_AT_ChangeOwner {
				owners++
			}
		}
		switch owners {
		case 0:
		case len(n.AlterTableStmt.Cmds):
			return true, nil
		default:
			return false, n.AlterTableStmt
		}
	}
	return false, nil
}

// runAdmitted runs an admitted file whole, as Dispatch's runner would, unjudged. Each object it
// creates takes the mark of the head's record or owner-file entry of its kind and name, else
// unowned, and is added to created by kind and name.
func (r *scratchRun) runAdmitted(ctx context.Context, migration pgmigrate.Migration, head *tables.Set, created map[ownerObject]bool) (err error) {
	s, err := r.openSession(ctx, migration.NonTransactional, "")
	if err != nil {
		return err
	}
	defer func() { err = finishSession(s, err) }()
	before, err := s.snapshot()
	if err != nil {
		return err
	}
	if migration.NonTransactional {
		err = pgmigrate.ExecNonTransactional(ctx, s.conn, migration, nil)
	} else {
		err = pgmigrate.Exec(ctx, s.tx, migration, nil)
	}
	if err != nil {
		return fmt.Errorf("PostgreSQL refused the admitted file: %w", err)
	}
	after, err := s.snapshot()
	if err != nil {
		return err
	}
	objects, err := s.createdObjects(changes(before, after))
	if err != nil {
		return err
	}
	for _, o := range objects {
		created[ownerObject{o.registry(), o.name}] = true
	}
	_, err = s.mark(objects, func(o markableObject) string { return o.registry().owner(head, o.name) })
	return err
}

func (a addedMigrations) report(out io.Writer, pr uint) {
	for _, file := range a.admitted {
		fmt.Fprintf(out, "edited-migrations: PR #%d admits %s without an owner line\n", pr, file)
	}
	for _, err := range a.refusals {
		fmt.Fprintf(out, "edited-migrations: %v\n", err)
	}
	for _, err := range a.records {
		fmt.Fprintf(out, "edited-migrations: records: %v\n", err)
	}
}

func (a addedMigrations) printTags(stdout io.Writer) error {
	for _, tag := range a.tags {
		if _, err := fmt.Fprintln(stdout, tag); err != nil {
			return fmt.Errorf("write contract tags: %w", err)
		}
	}
	return nil
}

func readContracts(sql string) ([]string, error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return nil, fmt.Errorf("scan SQL comments: %w", err)
	}
	var tags []string
	var previousContractLine int
	line, lineStart, offset := 1, 0, 0
	for _, token := range scan.Tokens {
		lineComment := token.Token == pg.Token_SQL_COMMENT
		if !lineComment && token.Token != pg.Token_C_COMMENT {
			continue
		}
		comment := sql[token.Start+2 : token.End]
		if !lineComment {
			comment = strings.TrimSuffix(comment, "*/")
		}
		body := strings.TrimSpace(comment)
		preceding := sql[offset:token.Start]
		line += strings.Count(preceding, "\n")
		if newline := strings.LastIndexByte(preceding, '\n'); newline >= 0 {
			lineStart = offset + newline + 1
		}
		offset = int(token.Start)
		standalone := lineComment && strings.TrimSpace(sql[lineStart:offset]) == ""
		if tag, ok := strings.CutPrefix(body, "contract:"); ok && standalone {
			tag = strings.TrimSpace(tag)
			match := contractTag.FindStringSubmatch(tag)
			if match == nil {
				return nil, fmt.Errorf("line %d: contract must name a legion-envoy-v<major>.<minor>.<patch> release tag", line)
			}
			if version.Compare("go"+match[1], "go"+contractFloor) < 0 {
				return nil, fmt.Errorf("line %d: contract tag %s is below legion-envoy-v%s", line, tag, contractFloor)
			}
			tags = append(tags, tag)
			previousContractLine = line
			continue
		}
		// Squawk trims a trailing comment and accepts both SQL comment forms.
		body, _, _ = strings.Cut(body, "--")
		switch {
		case strings.HasPrefix(body, "squawk-ignore-file"):
			return nil, fmt.Errorf("line %d: squawk-ignore-file is not allowed; ignore an individual rule at its statement", line)
		case strings.TrimSpace(body) == "squawk-disable-assume-in-transaction":
			return nil, fmt.Errorf("line %d: only the pgmigrate:non-transactional header can change the transaction mode", line)
		}
		if rules, ok := strings.CutPrefix(body, "squawk-ignore"); ok {
			for rule := range strings.SplitSeq(rules, ",") {
				switch rule = strings.TrimSpace(rule); rule {
				case "ban-drop-column", "ban-drop-table", "renaming-column", "renaming-table", "changing-column-type":
					if !standalone || previousContractLine == 0 || previousContractLine != line-1 {
						return nil, fmt.Errorf("line %d: put -- contract: legion-envoy-v<version> on the line immediately before the -- squawk-ignore for %s", line, rule)
					}
				}
			}
		}
	}
	return tags, nil
}
