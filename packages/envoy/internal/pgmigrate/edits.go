package pgmigrate

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// EditRule is what CheckEdits holds a store's landed migrations to, the forward migrations its base
// commit holds, when the head changes one.
type EditRule int

const (
	// ReplacesRule is the chain of replaces lines alone: a head file that differs from the base's
	// begins its replaces lines with the base's chain, so every database the base accepts boots on
	// the head. The broker's store keeps it.
	ReplacesRule EditRule = iota
	// StatementRule holds the statements and the directive lines of a landed migration as the base
	// has them, then the chain: a database that applied the base's text keeps what that text made,
	// while a fresh database applies the head's, so a head that changes a statement, or a directive
	// line compared byte for byte, can make the two differ, which no replaces line mends. The rule
	// holds the exact text, so no one has to judge whether an edit changes what a database does. An
	// edit of a comment or of the space between tokens that leaves every directive line as it is,
	// on the same line, passes with its replaces lines. Dispatch's store takes it.
	StatementRule
)

// String names the rule as Write prints it.
func (r EditRule) String() string {
	switch r {
	case ReplacesRule:
		return "replaces rule"
	case StatementRule:
		return "statement rule"
	}
	return fmt.Sprintf("EditRule(%d)", int(r))
}

// EditCheck is CheckEdits' answer for one store's set: how many files the base holds were compared
// with the head's file of the same version, under which rule, and how each compared; how many
// migrations the head adds; and, for a store whose added migrations are judged, CheckAdded's answer.
type EditCheck struct {
	Store string
	// Rule is the rule the store's files were held to.
	Rule EditRule
	// Compared is the number of the base's forward migration files.
	Compared int
	// Unchanged is the number whose head file has the base file's identity.
	Unchanged int
	// Declared is the number whose head file differs and accepts what a database the base accepts
	// records of it: the head's replaces lines begin with the base's chain (chainLine), every
	// identity and text the base's file is or names.
	Declared int
	// Refusals name each base file whose head file changes a statement or a directive line of it,
	// under StatementRule; each whose head file a database the base accepts refuses, or that does
	// not keep a line of the base's chain at its place in it; and each the head no longer has a
	// file of the version for.
	Refusals []error
	// Added is the number of the head's forward migrations whose version the base lacks: the
	// migrations the change adds.
	Added int
	// ChecksAdded says the store's added migrations were held to CheckAdded, whose refusals are
	// AddedRefusals; Write prints their line only then.
	ChecksAdded   bool
	AddedRefusals []error
}

// CheckEdits compares each forward migration of base, the set a base commit holds as Load gives
// it, with the head's file of the same version (head, as Load gives it). A database the base's
// runner accepts records, of each version, an identity the base's file is or names in a replaces
// line and, where a runner applied the file, the base file's text or one its replaces lines name:
// a release whose file was an earlier edit applied that one. The head's file must accept all of
// them, as Reconcile judges them, or the runner refuses that database at its next boot. So a head
// file that differs from the base's begins its replaces lines with the base's chain, in its order,
// each line naming the same file and text: the base's replaces lines, then the base file itself,
// as every edit keeps the lines before it, adds the one naming the file it edits, then its own.
// The first line is the identity a runner records (Migration.RecordedIdentity), so a head whose
// first differs records what the base refuses. A pull request that edits an applied migration in
// place, a comment included, is caught here, before any database boots it. A base file whose
// version the head has no file for is refused as well: every database that ran it keeps a version
// no file of the head names.
//
// rule is the store's (EditRule). Under ReplacesRule the chain is all CheckEdits holds. Under
// StatementRule a head file that differs from the base's must also hold the base's statements,
// token for token as Postgres reads them, and its -- pgmigrate: directive lines, byte for byte on
// the same lines (landedDifference), or it is refused before the chain is read, naming the file,
// the line, and the token or directive line that differs, with the base's where it has one, and
// asking for a new migration: no replaces line is offered as the remedy, since a database that
// applied the base's text would keep what that text made.
func CheckEdits(store string, rule EditRule, base, head []Migration) *EditCheck {
	byVersion := make(map[int]Migration, len(head))
	for _, migration := range head {
		byVersion[migration.Version] = migration
	}
	// Each version the base holds that the head holds too is landed, not added.
	check := &EditCheck{Store: store, Rule: rule, Compared: len(base), Added: len(byVersion)}
	for _, file := range base {
		first := file.RecordedIdentity()
		migration, ok := byVersion[file.Version]
		if ok {
			check.Added--
		}
		chain := brokenChain(file, migration)
		// Only a head file whose text differs from the base's can differ in a token or a directive
		// line, so a file the head keeps is not scanned.
		var landed string
		changed := false
		if rule == StatementRule && ok && migration.Checksum != file.Checksum {
			landed, changed = landedDifference(file, migration)
		}
		switch {
		case !ok:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"the base holds %s and this head has no migration of version %d: every database that ran it keeps a version no file of this head names; keep the file",
				file.Identity(), file.Version))
		case migration.Identity() == file.Identity():
			check.Unchanged++
		case changed:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration",
				landed))
		case migration.RecordedIdentity() != first:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s is %s, and a database the base migrated records version %d as %s, the first identity of the base's %s, which this head's file does not record: that database refuses this head at its next boot; leave the file as the base has it, or make this line its first replaces line, before any other: -- replaces: %s",
				migration.Name, migration.Identity(), file.Version, first, file.Name, first))
		case chain >= 0:
			// The first line is the first identity, which the case above holds; each later one is an
			// identity the base accepts, whose text a release before the base applied. A head that
			// accepts that identity at another place refuses no database for it, but every edit keeps
			// the lines before it in their order.
			line, what := chainLine(file, chain), "the base's replaces line"
			if chain == len(file.Replaces) {
				what = "the base's own identity"
			}
			switch {
			case line == migration.Identity() || slices.Contains(migration.Replaces, line):
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and does not keep %s -- replaces: %s at its place in the base's order: every edit keeps the replaces lines before it, in their order, then the one naming the file it edits, and adds its own after them; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), what, line, keptLines(file)))
			case migration.acceptsText(line.Checksum):
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and names the text of %s -- replaces: %s only under another file name, so it does not accept that identity: a database the base accepts may record version %d as %s, and it refuses this head at its next boot; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), what, line, file.Version, line, keptLines(file)))
			case chain == len(file.Replaces):
				// The head's own text is the first identity when it declares nothing; any line
				// changes that text, so the first identity must then be declared first.
				add := "add this line after the base's replaces lines: -- replaces: " + line.String()
				if len(migration.Replaces) == 0 {
					add = "add these two lines, in this order: -- replaces: " + first.String() + " and -- replaces: " + line.String()
				}
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and a database the base migrated may have applied the base's text of version %d, %s, which this head's file does not accept: that database refuses this head at its next boot; leave the file as the base has it, or %s",
					migration.Name, migration.Identity(), file.Version, line, add))
			default:
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and drops the base's replaces line -- replaces: %s: a database that a release of that text created from empty applied it under version %d, the base accepts that database, and it refuses this head at its next boot; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), line, file.Version, keptLines(file)))
			}
		default:
			check.Declared++
		}
	}
	return check
}

// chainLine is line i of base's chain, the replaces lines a head file that differs from base
// begins with: base's own replaces lines, in their order, then base's identity.
func chainLine(base Migration, i int) Identity {
	if i < len(base.Replaces) {
		return base.Replaces[i]
	}
	return base.Identity()
}

// brokenChain is the index of the first line of base's chain after its first (chainLine) that
// head's replaces lines do not hold at the same index, or -1 where they begin with the whole
// chain. The first line is the identity a runner records (Migration.RecordedIdentity), which
// CheckEdits compares on its own: a head that declares nothing and is the base's first file holds
// it too. A base that declares nothing has a chain of one line, its own identity.
func brokenChain(base, head Migration) int {
	for i := 1; i <= len(base.Replaces); i++ {
		if i >= len(head.Replaces) || head.Replaces[i] != chainLine(base, i) {
			return i
		}
	}
	return -1
}

// keptLines writes base's chain (chainLine) as replaces lines: base's own, in their order, then
// the one naming base itself.
func keptLines(base Migration) string {
	lines := make([]string, 0, len(base.Replaces))
	for _, replaced := range base.Replaces {
		lines = append(lines, "-- replaces: "+replaced.String())
	}
	return strings.Join(lines, ", ") + " and -- replaces: " + base.Identity().String()
}

// Write prints the check, one fact to a line, each naming the store and its rule. A check that
// compared no file says so: it saw nothing, which is no pass. For a store whose added migrations
// were judged (ChecksAdded), a line counts them and CheckAdded's refusals, each on a line of its own.
func (c *EditCheck) Write(w io.Writer) {
	if c.Compared == 0 {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: NOTHING COMPARED: the base holds no forward migration of this store\n", c.Store, c.Rule)
	} else {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: compared the %d migrations the base holds: %d unchanged, %d edited accepting what the base records, %d refused\n",
			c.Store, c.Rule, c.Compared, c.Unchanged, c.Declared, len(c.Refusals))
		for _, refusal := range c.Refusals {
			_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: REFUSED %v\n", c.Store, c.Rule, refusal)
		}
	}
	if !c.ChecksAdded {
		return
	}
	_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: read the %d migrations this head adds: %d refused\n", c.Store, c.Rule, c.Added, len(c.AddedRefusals))
	for _, refusal := range c.AddedRefusals {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: REFUSED %v\n", c.Store, c.Rule, refusal)
	}
}

// largeTableReviewed opens CheckAdded's waiver: a -- comment of it, with a reason after it, right
// before a statement admits a form of that statement that has no cheap route.
const largeTableReviewed = directivePrefix + "large-table-reviewed"

// The routes CheckAdded's refusals give.
const (
	markedBuildRoute  = "an added migration builds no index of a table of its base without `concurrently`: write a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`"
	uniqueBuildRoute  = "an added migration builds no unique index of a table of its base without `concurrently` and no waiver: write a marked unique build whose index holds the key, with no constraint (drop the constraint first if it exists), in a migration of its own whose first line is `-- pgmigrate:non-transactional`; or merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the table stays below the bound in production, after the statement for a rewrite, or, for a table above the bound before the statement, that the release accepts the guard's refusal, which the guard gives at the step on a table above its bound"
	reindexBuildRoute = "an added migration rebuilds no index of a table of its base without `concurrently`: write a marked build of the same definition under a new name, in a migration of its own whose first line is `-- pgmigrate:non-transactional`, and retire the old index (store.RetiredIndexes)"
	readableSQLRoute  = "no waiver admits it; a body runs through `execute` only a `format` template in the plain shape that holds a data statement, so write any other statement at the top level of a migration: the template holds no quote of either kind, no backslash, no comment and no dollar quote, and each of its placeholders is a plain `%I`, a plain `%L`, or a plain `%s` of a variable that the enclosing block declares as `smallint`, `integer`, `int` or `bigint`, standing between a space, `(`, `,` or `.` and a space, `)`, `,`, `.` or the template's end; and no do body, function body or execute string holds a backslash right before a `'` in a plain string, which ends the string elsewhere once `standard_conforming_strings` is off: write the string as an `E'…'` literal with the backslash doubled, which reads alike whatever that setting says"
	unclassifiedRoute = "no waiver admits it; classify the head in pgmigrate's statement reader first, with its libpg_query row (TestReadStatementsReadsEachMigrationAsLibpgQueryDoes)"
	renameRoute       = "no waiver admits it; define the function under the new name with a new create function, and drop the old one in a later migration"
	schemaRenameRoute = "no waiver admits it; no migration route renames a schema: Dispatch keeps its relations in `public`, and a person plans such a change outside the migrations"
	typeRoute         = "no waiver admits it; create a new type, and a column of it by the new-column route (store/README.md, \"Rolling releases\")"
	constraintRoute   = "no waiver admits it; write the constraint out at the top level of a migration, its kind and its columns (check, foreign key, unique, primary key or exclude), so the reader can tell whether it builds an index: a placeholder never stands for a whole constraint"
	reviewedRoute     = "this form has no cheap route, and the guard refuses it at the step on a table above its bound: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the table stays below the bound in production, after the statement for a rewrite, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
	bodyRoute         = "no waiver admits it; move the statement out of the body or the `execute` to the top level of a migration, outside any do block, function or procedure, where the guard judges it in the run's order and its own route applies (a marked build for an index); a body, and an `execute` of a `format` template, runs data statements alone: row writes, reads, truncate, lock table, PL/pgSQL's control and messages, create role, an alter role that sets neither search_path nor standard_conforming_strings, and grant or revoke of a role"
	publicRoute       = "no waiver admits it; a temporary relation, an object of another schema and a change of search_path or standard_conforming_strings give way to an object of `public` and names that need no path, a definition under the name of a `pg_catalog` function or type takes another name, and an execute template writes its on conflict table, conflict target and constraint out in its text"
	rootRoute         = "no waiver admits it; make the partition a partition of the tree's root"
	domainRoute       = "no waiver admits it; check and default the domain with `pg_catalog` functions that run no query, `pg_catalog`'s operators and casts to `pg_catalog`'s types, and move what another function does to a statement of the migration"
	objectRoute       = "no waiver admits it; call the function by its name in the statement that needs it, and use `pg_catalog`'s operators, operator classes and families, casts, aggregates and types"
	functionRoute     = "PostgreSQL runs that function inside the statement, and again wherever it runs the expression the statement stores, where the guard's measure of the table before the statement cannot see what the function writes: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the reviewer read the function and that the table stays below the bound in production through the statement, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
	definitionsRoute  = "it builds indexes from the definitions the catalog holds and runs each function they name, with its parameters' defaults and a SQL function's body, which PostgreSQL inlines, inside the statement, where the guard's measure of the table before the statement cannot see what that function writes: merge it only with a " + largeTableReviewed + " <reason> line right before the statement, whose reason says that the reviewer read each function the definitions name and that the table stays below the bound in production through the statement, or, for a table above the bound before the statement, that the release accepts the guard's refusal"
)

// CheckAdded reads each migration head adds to base, one whose version base lacks (both sets as
// Load gives them, in version order), as Dispatch's store holds its added migrations before the
// merge, and answers a refusal of each statement it refuses. It reads with the guard's reader and
// list (ReadPlaced, AnySizeRefusal), so CI and the guard cannot differ on a form that needs no
// catalog: each statement AnySizeRefusal refuses is refused with no waiver, a statement of a body
// or an execute that is no data statement among them, but for what an entry of admitted, the
// caller's list (store.AdmittedAnySize for Dispatch), lifts where it names the migration
// (AdmittedTexts.Entry). A landed entry admits its text as written: the text is not judged, and
// each table it changes by DDL counts as a table of the base from it on, since CheckAdded does not
// follow its bodies. A new entry lifts only the refusal of its do bodies' DDL (BodyDDL), in a body
// written in a dollar quote and, for a template's statement, with a format call that passes only
// variables and literals, so the guard's runner can measure its table right before it: each such
// statement is judged as a top-level statement under a waiver, the entry's reason standing as it,
// and each table it changes counts as a table of the base from it on, since a branch of the body
// decides whether it ran; every other rule holds the whole text.
//
// Every name is public's: a relation of another schema or a temporary one is refused at any size,
// so CheckAdded keeps one map of public's tables by name. The base's tables are those its text
// leaves: a create table adds one, a rename adds its new name, and a top-level rename or drop also
// takes the old name away, since only a top-level statement surely ran where the migration
// applied. Then, in the order the change runs them, a plain create table adds a table the change
// creates; a create table if not exists, a temporary table and a table of another schema never do,
// since the store or the base can hold the table already. A table the change creates counts as a
// table of the base once the change attaches a table of the base to it or makes one its
// inheritance child, or a statement of the change writes rows into it from a table of the base
// (insert … select, create table … as, select … into, update … from). The guard measures a table
// again right before each statement it judges by size, so every other way rows reach a table is
// its to meet. A rename moves a table, with its mark, to its new name, and a name the map does not
// hold, and a placeholder, counts as a table of the base. It reads an index's name against each
// index of the base (addedRule.baseIndex), a constraint's new name after a rename constraint among
// them. An attach or a partition of that makes a partition tree deeper than one level is refused
// at any size, from the base's replay and the change, in either order: the partition already holds
// partitions, or is a partitioned table of the base, whose partitions the store may make at run
// time, or the parent is a partition itself.
//
// It reads each statement as Statements splits the text, with the do and function bodies the
// statement holds, and then the body of each function it calls that an earlier migration of head
// defines (FollowCalls over DefinedBelow), as a body the calling migration holds. On a table of the
// base it refuses a non-unique index build without CONCURRENTLY but ON ONLY a partitioned table, a
// reindex table, and a reindex index of any index but one an earlier statement of the change
// built by that known name on a table it creates (RelationName.Same) and that no index of the
// base bears the name of, each with a marked build as its route; a later rename, drop or build
// under that name takes the index's mark away. No comment changes these: a -- squawk-ignore line is
// a comment. On every table, one the change creates included, it refuses a rewrite (a
// TableRewrite, an AlterColumnType, an added column that is stored generated, identity, of a serial
// type or with a default calling a function other than now, statement_timestamp and
// transaction_timestamp) and a ClusterTable, since the guard reads a table's size only before the
// statement and the run can fill a table it creates before then. For the same reason it refuses
// there a statement that names a function outside pg_catalog, or one of RunsQuery's, in an
// expression it stores or runs (Placed.NamedFunctions), which runs inside the statement, and each
// attach partition, partition of and reindex, which build indexes from the definitions the catalog
// holds and run each function they name. On a table of the base it also refuses a unique index
// build without CONCURRENTLY, a unique constraint and an inline unique, with a marked unique build
// as their other route, a primary key or exclusion constraint, an added column that is a primary
// key, and an AlterIndexOther of an index the change did not build on a table it creates. Each of
// these passes only where a largeTableReviewed comment with a reason stands between the end of the
// statement before it and the statement's first token: these forms have no cheap route, and the
// guard still judges each at the step. A key that a waived unique key of any form adds is one a
// later migration may name only where no marked build declares the same key (store's
// later-migrations rule, MarkedBuildRefusals).
func CheckAdded(base, head []Migration, admitted AdmittedTexts) []error {
	rule := addedRule{tables: map[string]*addedTable{}, indexes: map[string]bool{}}
	landed := make(map[int]bool, len(base))
	for _, migration := range base {
		landed[migration.Version] = true
		placed, _, err := ReadPlaced(migration.SQL)
		if err != nil {
			// A name the map lacks counts as a table of the base, so a landed text the reader
			// refuses only leaves the map to refuse more.
			continue
		}
		for _, p := range placed {
			rule.land(p)
		}
	}
	for _, migration := range head {
		if landed[migration.Version] {
			continue
		}
		entry, listed := admitted.Entry(migration)
		if listed && entry.Landed {
			rule.admit(migration)
			continue
		}
		rule.read(head, migration, listed)
	}
	return rule.refusals
}

// eachStatement reads text as Statements splits it, and gives read each statement's gap, the space
// and comments since the statement before, with ReadPlaced's reading of the statement; a statement
// the reader refuses ends the reading with its error.
func eachStatement(text string, read func(gap string, placed []Placed, calls []RelationName)) error {
	tokens, err := significantTokens(text)
	if err != nil {
		return err
	}
	end := 0
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			placed, calls, err := ReadPlaced(text[tokens[from].start:tokens[to-1].end])
			if err != nil {
				return err
			}
			read(text[end:tokens[from].start], placed, calls)
		}
		if to < len(tokens) {
			end = tokens[to].end
		}
		from = to + 1
	}
	return nil
}

// addedTable is what CheckAdded's map holds of a table: whether the change created it and no rows
// of the base reach it, whether it is partitioned, the partitioned table it is a partition of and
// how many partitions it holds, and the tables whose rows hold its rows, its parents.
type addedTable struct {
	created, partitioned bool
	parent               *addedTable
	partitions           int
	feeds                []*addedTable
}

// hold makes t a table of the base, and each of its parents.
func (t *addedTable) hold() {
	if !t.created {
		return
	}
	t.created = false
	for _, fed := range t.feeds {
		fed.hold()
	}
}

// feed records that t's rows are rows of to from now on.
func (t *addedTable) feed(to *addedTable) {
	t.feeds = append(t.feeds, to)
	if !t.created {
		to.hold()
	}
}

// deepens says whether making child a partition of parent makes a partition tree deeper than one
// level.
func deepens(parent, child *addedTable) bool {
	return parent.parent != nil || child.partitions > 0 || child.partitioned && !child.created
}

// addedRule is CheckAdded's state as it reads a change in order: its map of public's tables by
// name, the name of each index of the base (one a base statement builds or renames to, or names by
// its constraint, check constraints among them, or renames a constraint to) and of each index or
// constraint of the base the change renames, the indexes the change has built by a known name on a
// table it creates, and its refusals.
type addedRule struct {
	tables   map[string]*addedTable
	indexes  map[string]bool
	built    []RelationName
	refusals []error
}

// publicName is the map's key of name, and whether name is public's: known, and of no other schema.
func publicName(name RelationName) (string, bool) {
	return name.Name, name.Known() && name.Schema == ""
}

// held is the map's table of name, or nil.
func (r *addedRule) held(name RelationName) *addedTable {
	if key, public := publicName(name); public {
		return r.tables[key]
	}
	return nil
}

// node is the map's table of name, which the map then holds as a table of the base where it held
// none: a name of another schema, and a placeholder, give a table of the base the map does not
// hold.
func (r *addedRule) node(name RelationName) *addedTable {
	if table := r.held(name); table != nil {
		return table
	}
	table := &addedTable{}
	if key, public := publicName(name); public {
		r.tables[key] = table
	}
	return table
}

// created says whether table is a table the change creates and no rows of the base reach.
func (r *addedRule) created(table RelationName) bool {
	held := r.held(table)
	return held != nil && held.created
}

// create adds the table s creates, created where created is set and s is a plain create, joined to
// its inheritance parents, and answers it, or nil where the map holds its name already (Postgres
// creates nothing then, or refuses), and for a temporary table or one of another schema, which is
// never public's.
func (r *addedRule) create(s CreateTable, created bool) *addedTable {
	key, public := publicName(s.Table)
	if !public || s.Temporary || r.tables[key] != nil {
		return nil
	}
	table := &addedTable{created: created && !s.IfNotExists, partitioned: s.Partitioned}
	r.tables[key] = table
	for _, parent := range s.Inherits {
		join(r.node(parent), table, false)
	}
	return table
}

// join makes child a partition of parent, where partition is set, or an inheritance child of it:
// parent's rows hold child's from then on.
func join(parent, child *addedTable, partition bool) {
	if parent == child {
		return
	}
	if partition {
		child.parent = parent
		parent.partitions++
	}
	child.feed(parent)
}

// detach takes the table of name out of its partition tree; its parent keeps the base's mark, since
// CI does not follow a detach back.
func (r *addedRule) detach(name RelationName) {
	if table := r.held(name); table != nil && table.parent != nil {
		table.parent.partitions--
		table.parent = nil
	}
}

// drop takes the name of table away.
func (r *addedRule) drop(table RelationName) {
	if r.held(table) != nil {
		r.detach(table)
		delete(r.tables, table.Name)
	}
}

// rename moves the table s renames to its new name, and also takes the old name away where moved
// is set; a relation that the map does not hold moves none.
func (r *addedRule) rename(s RenameRelation, moved bool) {
	table := r.held(s.Relation)
	if table == nil {
		return
	}
	if moved {
		delete(r.tables, s.Relation.Name)
	}
	if key, public := publicName(s.To); public {
		r.tables[key] = table
	}
}

// readsBase says whether a statement that reads reads, while it writes rows, a table of the base:
// a public name that is no table the change creates.
func (r *addedRule) readsBase(reads []RelationName) bool {
	return slices.ContainsFunc(reads, func(read RelationName) bool {
		_, public := publicName(read)
		return public && !r.created(read)
	})
}

// fill makes each table of writes a table of the base where the statement writing it reads a
// table of the base (readsBase).
func (r *addedRule) fill(writes, reads []RelationName) {
	if !r.readsBase(reads) {
		return
	}
	for _, written := range writes {
		if table := r.held(written); table != nil {
			table.hold()
		}
	}
}

// land follows p, a statement of the base, into the map: each create table adds a table of the
// base, each rename its new name, and a top-level rename or drop takes the old name away, as a
// top-level detach takes a partition out of its tree; partitions, inheritance and the names of
// indexes are kept wherever the statement stands.
func (r *addedRule) land(p Placed) {
	top := !p.InBody
	switch s := p.Statement.(type) {
	case CreateTable:
		if table := r.create(s, false); table != nil && s.PartitionOf != (RelationName{}) {
			join(r.node(s.PartitionOf), table, true)
		}
	case NoTable:
		if s.DropKind == DropTable && top {
			for _, table := range s.Dropped {
				r.drop(table)
			}
		}
	case RenameRelation:
		r.rename(s, top)
		if r.indexes[s.Relation.Name] && s.To.Known() {
			r.indexes[s.To.Name] = true
		}
	case AttachPartition:
		join(r.node(s.Table), r.node(s.Partition), true)
	case UnclassifiedAlter:
		if s.Inherits != (RelationName{}) {
			join(r.node(s.Inherits), r.node(s.Table), false)
		}
	case IndexBuildStatement:
		if s.Index.Known() {
			r.indexes[s.Index.Name] = true
		}
	case AddIndexConstraint:
		if s.Name != "" {
			r.indexes[s.Name] = true
		}
	case TableStatement:
		if s.Detached != (RelationName{}) && top {
			r.detach(s.Detached)
		}
		if s.Constraint != "" {
			r.indexes[s.Constraint] = true
		}
		if s.RenamedTo != "" {
			r.indexes[s.RenamedTo] = true
		}
	}
}

// admit follows migration, a text the list admits as written, as a text of the base, and makes
// each table it changes by DDL a table of the base.
func (r *addedRule) admit(migration Migration) {
	placed, _, err := ReadPlaced(migration.SQL)
	if err != nil {
		return
	}
	for _, p := range placed {
		r.land(p)
		r.holdTouched(p.Statement)
	}
}

// holdTouched makes each table st changes by DDL a table of the base.
func (r *addedRule) holdTouched(st Statement) {
	for _, touch := range Touches(st) {
		if table := r.held(touch.Relation); table != nil {
			table.hold()
		}
	}
}

// baseIndex says whether an index of the base may bear index's name: one the map of indexes
// holds, or the name PostgreSQL gives a key constraint of a table of the base (ChooseIndexName:
// <table>_pkey, or <table>, its columns and _key or _excl), whose columns the check does not read.
// A placeholder may name any.
func (r *addedRule) baseIndex(index RelationName) bool {
	if !index.Known() {
		return true
	}
	if r.indexes[index.Name] {
		return true
	}
	for name, table := range r.tables {
		if !table.created && (index.Name == name+"_pkey" || strings.HasPrefix(index.Name, name+"_") &&
			(strings.HasSuffix(index.Name, "_key") || strings.HasSuffix(index.Name, "_excl"))) {
			return true
		}
	}
	return false
}

// changeIndex says whether index names an index the change built by that known name on a table it
// creates, and no index of the base bears its name.
func (r *addedRule) changeIndex(index RelationName) bool {
	return slices.ContainsFunc(r.built, index.Same) && !r.baseIndex(index)
}

func (r *addedRule) refuse(format string, args ...any) {
	r.refusals = append(r.refusals, fmt.Errorf(format, args...))
}

// read judges each statement of migration, which head adds: the statements its text runs, then
// those of the bodies of the functions it calls, each under the waiver that stands before it.
// Where listed, a new entry of the list names migration, so each statement of its do bodies that
// BodyDDL lifts is judged as a top-level statement under a waiver, which the entry's reason stands
// as, and each table it changes counts as a table of the base from it on, since a branch of the
// body decides whether it ran.
func (r *addedRule) read(head []Migration, migration Migration, listed bool) {
	var define func(RelationName) []CreateFunction
	err := eachStatement(migration.SQL, func(gap string, placed []Placed, calls []RelationName) {
		waived := waiverIn(gap)
		for _, p := range placed {
			if listed && BodyDDL(p) {
				r.judge(migration.Name, Placed{Statement: p.Statement, NamedFunctions: p.NamedFunctions}, true)
				r.holdTouched(p.Statement)
				continue
			}
			r.judge(migration.Name, p, waived)
		}
		if len(calls) == 0 {
			return
		}
		if define == nil {
			define = DefinedBelow(head, migration.Version)
		}
		followed, err := FollowCalls(calls, define)
		if err != nil {
			r.refuse("%s: no check can follow what it calls: %v", migration.Name, err)
		}
		for _, f := range followed {
			r.judge(migration.Name+" calls "+qualifiedName(f.Function)+", whose body", Placed{Statement: f.Statement, InBody: true, Function: true, Template: f.Template}, waived)
		}
	})
	if err != nil {
		r.refuse("%s is a text the statement reader refuses, so no check can judge what it runs: %v", migration.Name, err)
	}
}

// waiverIn says whether gap, the space and comments before a statement's first token, holds a
// largeTableReviewed comment with a reason.
func waiverIn(gap string) bool {
	found := false
	_ = scanSQL(gap, func(token sqlToken) error {
		if token.kind != sqlComment {
			return nil
		}
		reason, ok := strings.CutPrefix(gap[token.start:token.end], largeTableReviewed)
		found = found || ok && strings.TrimLeft(reason, " \t") != reason && strings.TrimSpace(reason) != ""
		return nil
	})
	return found
}

// judge holds p, a statement of at (an added migration, or the body of a function it calls), to
// CheckAdded's rule, and keeps the map and the built indexes as p changes them. A statement it
// refuses at any size changes neither. A statement another rule refuses is not refused again for a
// function it names: that rule's waiver is the same one, or its route changes the statement.
func (r *addedRule) judge(at string, p Placed, waived bool) {
	if reason := AnySizeRefusal(p); reason != "" {
		r.refuseAtAnySize(at, p, reason)
		return
	}
	before := len(r.refusals)
	switch s := p.Statement.(type) {
	case CreateTable:
		table := r.create(s, true)
		if table == nil {
			break
		}
		if s.PartitionOf != (RelationName{}) {
			parent := r.node(s.PartitionOf)
			if deepens(parent, table) {
				r.refuseDeeper(at, "creates "+tableName(s.Table)+" as a partition of "+tableName(s.PartitionOf))
				break
			}
			join(parent, table, true)
			if !waived {
				r.refuse("%s creates %s as a partition of %s: %s", at, tableName(s.Table), tableName(s.PartitionOf), definitionsRoute)
			}
		}
		if r.readsBase(s.Reads) {
			table.hold()
		}
	case DML:
		r.fill(s.Writes, s.Reads)
	case NoTable:
		if s.DropKind == DropTable {
			for _, table := range s.Dropped {
				r.drop(table)
			}
		}
	case TableStatement:
		if s.RenamedTo != "" && r.baseIndex(RelationName{Name: s.Constraint}) {
			r.indexes[s.RenamedTo] = true
		}
		if s.Detached != (RelationName{}) {
			r.detach(s.Detached)
		}
	case RenameRelation:
		r.rename(s, true)
		if r.baseIndex(s.Relation) && s.To.Known() {
			r.indexes[s.To.Name] = true
		}
		// The new name now names the renamed relation, so an index the change built keeps its mark
		// only if it is that relation.
		moved := slices.ContainsFunc(r.built, s.Relation.Same)
		r.built = slices.DeleteFunc(r.built, func(index RelationName) bool { return index.Same(s.Relation) || index.Same(s.To) })
		if moved && s.To.Known() {
			r.built = append(r.built, s.To)
		}
	case IndexDropStatement:
		for _, index := range s.Indexes {
			r.built = slices.DeleteFunc(r.built, index.Same)
		}
	case IndexBuildStatement:
		r.built = slices.DeleteFunc(r.built, s.Index.Same)
		onOnly := s.Only && r.held(s.Table) != nil && r.held(s.Table).partitioned
		switch {
		case r.created(s.Table):
			if s.Index.Known() {
				r.built = append(r.built, s.Index)
			}
		case !s.Concurrent && s.Unique && !onOnly:
			if !waived {
				r.refuse("%s runs %s, a table of its base: %s", at, buildForm(s), uniqueBuildRoute)
			}
		case !s.Concurrent && !onOnly:
			r.refuse("%s runs %s, a table of its base: %s", at, buildForm(s), markedBuildRoute)
		}
	case AddIndexConstraint:
		switch {
		case r.created(s.Table):
		case s.Kind == ConstraintUnique:
			if !waived {
				r.refuse("%s adds a unique constraint%s to %s, a table of its base: %s", at, prefixed(" ", s.Name), tableName(s.Table), uniqueBuildRoute)
			}
		case !waived:
			r.refuse("%s runs add %s constraint%s on %s, a table of its base: %s", at, s.Kind, prefixed(" ", s.Name), tableName(s.Table), reviewedRoute)
		}
	case AddColumn:
		column := s.Column
		if waived {
			break
		}
		if !r.created(s.Table) {
			if column.Unique {
				r.refuse("%s adds the column %s with an inline unique to %s, a table of its base: %s", at, column.Name, tableName(s.Table), uniqueBuildRoute)
				break
			}
			if form := columnRewrite(column); form != "" {
				r.refuse("%s runs add column %s %s on %s, a table of its base: %s", at, column.Name, form, tableName(s.Table), reviewedRoute)
			}
			break
		}
		// columnRewrite names a primary key too, which builds an index and stays free on a table the
		// change creates.
		rewrite := column
		rewrite.PrimaryKey = false
		if form := columnRewrite(rewrite); form != "" {
			r.refuse("%s runs add column %s %s on %s: %s", at, column.Name, form, r.rewritten(s.Table), reviewedRoute)
		}
	case ReindexTable:
		switch {
		case !r.created(s.Table):
			r.refuse("%s runs reindex table %s, a table of its base: %s", at, tableName(s.Table), reindexBuildRoute)
		case !waived:
			r.refuse("%s runs reindex table %s, a table the change creates: %s", at, tableName(s.Table), definitionsRoute)
		}
	case ReindexIndex:
		switch {
		case !r.changeIndex(s.Index):
			r.refuse("%s runs reindex index %s, which is no index the change alone built by that name on a table it creates, so an index of a table of its base: %s", at, qualifiedName(s.Index), reindexBuildRoute)
		case !waived:
			r.refuse("%s runs reindex index %s, an index the change built on a table it creates: %s", at, qualifiedName(s.Index), definitionsRoute)
		}
	case TableRewrite:
		if !waived {
			r.refuse("%s runs %s on %s: %s", at, s.Kind, r.rewritten(s.Table), reviewedRoute)
		}
	case AlterColumnType:
		if !waived {
			r.refuse("%s runs alter column %s type %s on %s: %s", at, s.Column, s.Type, r.rewritten(s.Table), reviewedRoute)
		}
	case ClusterTable:
		if !waived {
			r.refuse("%s runs cluster on %s: %s", at, r.rewritten(s.Table), reviewedRoute)
		}
	case AttachPartition:
		parent, partition := r.node(s.Table), r.node(s.Partition)
		if deepens(parent, partition) {
			r.refuseDeeper(at, "attaches to "+tableName(s.Table)+" the partition "+tableName(s.Partition))
			break
		}
		switch {
		case !partition.created && !waived:
			r.refuse("%s attaches to %s the partition %s, a table of its base: %s", at, tableName(s.Table), tableName(s.Partition), reviewedRoute)
		case !waived:
			r.refuse("%s attaches to %s the partition %s, a table the change creates: %s", at, tableName(s.Table), tableName(s.Partition), definitionsRoute)
		}
		join(parent, partition, true)
	case UnclassifiedAlter:
		if s.Inherits != (RelationName{}) {
			join(r.node(s.Inherits), r.node(s.Table), false)
		}
	case AlterIndexOther:
		if !r.changeIndex(s.Index) && !waived {
			r.refuse("%s runs alter index %s, which is no index the change alone built on a table it creates, so an index of a table of its base: %s", at, qualifiedName(s.Index), reviewedRoute)
		}
	}
	if len(p.NamedFunctions) > 0 && !waived && len(r.refusals) == before {
		r.refuse("%s runs %s, which names %s, a function outside pg_catalog or one that runs a query or reads a relation given to it, in an expression it stores or runs: %s", at, anySizeForm(p.Statement), p.NamedFunctions[0], functionRoute)
	}
}

// refuseAtAnySize refuses p, which AnySizeRefusal refuses for reason, with the route of its form.
func (r *addedRule) refuseAtAnySize(at string, p Placed, reason string) {
	route := publicRoute
	switch p.Statement.(type) {
	case Unclassified:
		route = unclassifiedRoute
	case DynamicSQL:
		route = readableSQLRoute
	case PlaceholderConstraint:
		route = constraintRoute
	case AlterTypeAttribute:
		route = typeRoute
	case RenameFunction:
		route = renameRoute
	case RenameSchema:
		route = schemaRenameRoute
	default:
		// A statement refused for its own text, a setting's change among them, is refused at top
		// level too, so moving it out of the body is no route.
		switch {
		case FunctionObject(p.Statement):
			route = objectRoute
		case CallingDomain(p.Statement):
			route = domainRoute
		case textRefusal(p.Statement) == "" && (p.InBody || p.Template) && !dataStatement(p.Statement):
			route = bodyRoute
		}
	}
	r.refuse("%s runs %s: %s, which CI and the guard refuse at any size: %s", at, anySizeForm(p.Statement), reason, route)
}

// refuseDeeper refuses an attach or a partition of, which form writes, that makes a partition tree
// deeper than one level.
func (r *addedRule) refuseDeeper(at, form string) {
	r.refuse("%s %s, which makes a partition tree deeper than one level, which CI and the guard refuse at any size: %s", at, form, rootRoute)
}

// anySizeForm writes st as a refusal at any size names it.
func anySizeForm(st Statement) string {
	switch s := st.(type) {
	case Unclassified:
		return fmt.Sprintf("%q", s.Head)
	case DynamicSQL:
		return "an execute"
	case DML:
		return "a data statement"
	case CreateFunction:
		return "create function " + qualifiedName(s.Name)
	case AlterFunction:
		return "alter function " + qualifiedName(s.Function)
	case RenameFunction:
		return "alter function " + qualifiedName(s.Function) + ", renaming or moving it to " + qualifiedName(s.To)
	case RenameSchema:
		return "alter schema " + s.Schema + " rename to " + s.To
	case AlterTypeAttribute:
		return "alter type " + qualifiedName(s.Type) + " with an attribute change"
	case CreateType:
		return "create type " + qualifiedName(s.Type)
	case AlterDomain:
		return "a definition or change of the domain " + qualifiedName(s.Domain)
	case RenameType:
		return "a rename or schema move of the type " + qualifiedName(s.From)
	case RenameColumn:
		return "rename column " + s.From + " on " + qualifiedName(s.Table)
	case Truncate:
		return "truncate " + qualifiedName(s.Table)
	}
	return bodyForm(st)
}

// buildForm writes s as its refusal names it: create [unique] index [name] on [only] table.
func buildForm(s IndexBuildStatement) string {
	form := "create index"
	if s.Unique {
		form = "create unique index"
	}
	if s.Index.Known() || s.Index.Placeholder != "" {
		form += " " + qualifiedName(s.Index)
	}
	if s.Only {
		form += " on only "
	} else {
		form += " on "
	}
	return form + tableName(s.Table)
}

// tableName names table in a refusal: a placeholder as the template that names it.
func tableName(table RelationName) string {
	if table.Placeholder != "" {
		return "the table an execute template names with " + table.Placeholder
	}
	return qualifiedName(table)
}

// rewritten names table in the refusal of a rewrite or a cluster, which CheckAdded refuses without
// the waiver on every table.
func (r *addedRule) rewritten(table RelationName) string {
	if r.created(table) {
		return tableName(table) + ", a table the change creates, which the run may fill before this statement, the guard reading its size only before the statement"
	}
	return tableName(table) + ", a table of its base"
}

// prefixed is s after prefix, or "" where s is empty.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}
