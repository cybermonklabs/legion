package pgmigrate

import (
	"cmp"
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
	uniqueBuildRoute  = "an added migration builds no unique index of a table of its base without `concurrently` and no waiver: write a marked unique build whose index holds the key, with no constraint (drop the constraint first if it exists), in a migration of its own whose first line is `-- pgmigrate:non-transactional`; or merge it only with a " + largeTableReviewed + " <reason> line before the statement, or before the do block, create function or call that holds it, whose reason says that the table stays below the bound in production or that the release accepts the guard's refusal, which the guard gives at the step on a table above its bound"
	reindexBuildRoute = "an added migration rebuilds no index of a table of its base without `concurrently`: write a marked build of the same definition under a new name, in a migration of its own whose first line is `-- pgmigrate:non-transactional`, and retire the old index (store.RetiredIndexes)"
	readableSQLRoute  = "an added migration runs through a dynamic `execute` only SQL that the reader can read: write each statement out with its names in a string literal; a `format` template holds no quote of either kind, no backslash, no comment and no dollar quote, and each of its placeholders is a plain `%I` or `%L`, only for a part no check judges (such as an `alter role`'s role) and never for a table's or an index's name, which the later-migrations rule refuses in a placeholder, or a plain `%s` of a variable declared with the keyword type `smallint`, `integer`, `int` or `bigint` by the nearest enclosing block or for loop that declares it, standing between a space, `(`, `,` or `.` and a space, `)`, `,`, `.` or the template's end, where the base and the change define no function named `format` outside `pg_catalog`, which PostgreSQL would call in its place; and no do body, function body or execute string holds a backslash right before a `'` in a plain string, which ends the string elsewhere once `standard_conforming_strings` is off: write the string as an `E'…'` literal with the backslash doubled, which reads alike whatever that setting says"
	renameRoute       = "no waiver admits it; define the function under the new name with a new create function, and drop the old one in a later migration"
	schemaRenameRoute = "no waiver admits it; no migration route renames a schema: a person plans such a change outside the migrations"
	typeRoute         = "no waiver admits it; create a new type, and a column of it by the new-column route (store/README.md, \"Rolling releases\")"
	constraintRoute   = "no waiver admits it; write the constraint out in the template's text, its kind and its columns (check, foreign key, unique, primary key or exclude), so the reader can tell whether it builds an index: a placeholder never stands for a whole constraint"
	reviewedRoute     = "this form has no cheap route, and the guard refuses it at the step on a table above its bound: merge it only with a " + largeTableReviewed + " <reason> line before the statement, or before the do block, create function or call that holds it, whose reason says that the table stays below the bound in production or that the release accepts the guard's refusal"
	definitionRoute   = "no waiver admits it; move the statement out of the body to the top level of a migration, outside any function or procedure, where the guard judges its table's size and follows its names and trees, and where its own route applies (a marked build for an index); a function's or a procedure's body runs data statements alone (row writes, reads, truncate and lock, with PL/pgSQL's control and messages)"
)

// CheckAdded reads each migration head adds to base, one whose version base lacks (both sets as
// Load gives them, in version order), as Dispatch's store holds its added migrations before the
// merge, and answers a refusal of each statement it refuses. It keeps one map of table names as
// the guard does, by last name, whatever the schema each is written in: the tables of the base as
// its text leaves them (landedStatements), where each CreateTable, with its Partitioned, adds one
// and a RenameRelation of one adds its new name, and a top-level RenameRelation also takes one
// table of the old name away, as a top-level drop table takes one of its name away; then, in the
// order the change runs them, a CreateTable adds a table the change creates (an IF NOT EXISTS over
// a name the map holds changes nothing), a drop table removes one, a RenameRelation of any spelling
// whose relation is a table of the map moves it, with its mark, to the new name, where the name
// names one table alone, and an attach partition or an inherit that puts a table of the base under
// a table the change creates makes that table the base's (addedRule.holdBase). A name is a table
// the change creates only where every table the map holds of its last name is, so a temporary
// table, or one of another schema, that takes the name of a table of the base leaves the name the
// base's, whatever the search_path; a name the map does not hold, and a placeholder, counts as a
// table of the base. It reads an index's name the same way, against each index of the base
// (addedRule.baseIndex), a constraint's new name after a rename constraint among them.
//
// It reads each statement as Statements splits the text, with the do and function bodies the
// statement holds (ReadStatements), and then the body of each function it calls that an earlier
// migration of head defines (FollowCalls over DefinedBelow), judged as the calling migration's own
// and named in the refusal. A do body's statement other than a data statement is judged at its
// point and then not followed: each name it touches is unknown from it on, and from a loop's start
// for a statement of the loop, until a plain create of the name holds in the same arm (NameEffect,
// KnownNames), and an unknown name is a table of the base. It refuses, with no waiver, each kind
// RefusedAtAnySize names, a text the reader refuses, a call it cannot follow, and a definition of a
// function or procedure whose body runs a statement other than a data statement
// (DefinitionRefusals), on any table and whether or not anything calls it; and, on a table of the
// base, a non-unique index build without CONCURRENTLY but ON ONLY a partitioned table, a reindex
// table, and a reindex index of any index but one an earlier statement of the change built by
// that known name on a table the change creates (RelationName.Same) and that no index of the base
// bears the last name of, each with a marked build as its route; a later rename, drop or build
// under that name takes the index's mark away, so a swap of two indexes' names reads as an index
// of the base. No comment changes these: a -- squawk-ignore line is a comment. On a table of the
// base it also refuses a unique index build without CONCURRENTLY, a unique constraint and an
// inline unique, with a marked unique build as their other route, a TableRewrite, an
// AlterColumnType, a ClusterTable, a primary key or exclusion constraint, an added column that is
// a primary key, stored generated, identity, of a serial type or with a default calling a function
// other than now, statement_timestamp and transaction_timestamp, or whose type or default names
// what the base or the change holds outside pg_catalog (addedRule.shadowedColumn), an
// AttachPartition of a partition of the base, and an AlterIndexOther of an index the change did not
// build on a table it creates, unless a largeTableReviewed comment with a reason stands between
// the end of the statement before it and the statement's first token: these forms have no cheap
// route, and the guard still judges each at the step. The waiver before a statement covers the
// bodies it holds and the bodies it calls. A key a waived unique constraint or inline unique adds
// is one a later migration may name, and so is a waived plain unique build's key that no marked
// build declares (store's later-migrations rule, MarkedBuildRefusals).
func CheckAdded(base, head []Migration) []error {
	rule := addedRule{tables: map[string]addedTable{}, indexes: map[string]bool{}, follow: true}
	landed := make(map[int]bool, len(base))
	for _, migration := range base {
		landed[migration.Version] = true
		statements, topLevel, err := landedStatements(migration.SQL)
		if err != nil {
			// A name the map lacks counts as a table of the base, so a landed text the reader
			// refuses only leaves the map to refuse more.
			continue
		}
		for i, st := range statements {
			rule.shadows.Note(st)
			switch s := st.(type) {
			case CreateTable:
				rule.create(s, false)
			case NoTable:
				if s.DropKind == DropTable && topLevel[i] {
					for _, table := range s.Dropped {
						rule.remove(table)
					}
				}
			case RenameRelation:
				if table, ok := rule.tables[s.Relation.Name]; ok && s.Relation.Known() && s.To.Known() {
					if topLevel[i] {
						rule.remove(s.Relation)
						table.count = 1
					}
					rule.add(s.To.Name, table)
				}
				if rule.indexes[s.Relation.Name] && s.To.Known() {
					rule.indexes[s.To.Name] = true
				}
			case IndexBuildStatement:
				if s.Index.Known() {
					rule.indexes[s.Index.Name] = true
				}
			case AddIndexConstraint:
				if s.Name != "" {
					rule.indexes[s.Name] = true
				}
			case TableStatement:
				if s.Constraint != "" {
					rule.indexes[s.Constraint] = true
				}
				if s.RenamedTo != "" {
					rule.indexes[s.RenamedTo] = true
				}
			}
		}
	}
	for _, migration := range head {
		if !landed[migration.Version] {
			rule.read(head, migration)
		}
	}
	return rule.refusals
}

// landedStatements reads text, a migration of the base, as ReadStatements does, and says of each
// statement whether it stands at the top level of text, in no do body and in no body of a function
// or procedure text defines: only such a statement surely ran where the migration applied, so only
// its rename or drop takes a table away from the base's map.
func landedStatements(text string) ([]Statement, []bool, error) {
	tokens, err := significantTokens(text)
	if err != nil {
		return nil, nil, err
	}
	var statements []Statement
	var topLevel []bool
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			reader := effectsReader()
			if err := reader.readTokens(text, tokens[from:to]); err != nil {
				return nil, nil, err
			}
			body := false
			for i, st := range reader.statements {
				_, inDo := reader.places[i]
				statements, topLevel = append(statements, st), append(topLevel, !inDo && !body)
				_, defines := st.(CreateFunction)
				body = body || defines
			}
		}
		from = to + 1
	}
	return statements, topLevel, nil
}

// addedTable is what CheckAdded's map holds of a last name: how many tables of the base and the
// change bear it, and whether the change created each and each is partitioned.
type addedTable struct {
	count                int
	created, partitioned bool
}

// addedRule is CheckAdded's state as it reads a change in order: its map of table names by last
// name, the last name of each index of the base (one a base statement builds or renames to, or
// names by its constraint, check constraints among them, or renames a constraint to) and of each
// index or constraint of the base the change renames, the indexes the change has built by a known
// name on a table it creates, the names the change's do bodies leave unknown, the arms of the
// statement it judges and whether it follows that statement (NameEffect), what the base and the
// change hold outside pg_catalog that a format template's reading takes as pg_catalog's (Shadows),
// and its refusals.
type addedRule struct {
	tables   map[string]addedTable
	indexes  map[string]bool
	built    []RelationName
	known    KnownNames
	arms     []int
	follow   bool
	shadows  Shadows
	refusals []error
}

// add joins table to the tables the map holds of name.
func (r *addedRule) add(name string, table addedTable) {
	if held, ok := r.tables[name]; ok {
		table = addedTable{count: held.count + table.count, created: held.created && table.created, partitioned: held.partitioned && table.partitioned}
	}
	r.tables[name] = table
}

func (r *addedRule) create(s CreateTable, created bool) {
	if !s.Table.Known() {
		return
	}
	if _, held := r.tables[s.Table.Name]; held && s.IfNotExists {
		return
	}
	r.add(s.Table.Name, addedTable{count: 1, created: created, partitioned: s.Partitioned})
}

// table is what the map holds of the last name of table, a placeholder holding none.
func (r *addedRule) table(table RelationName) addedTable {
	if !table.Known() {
		return addedTable{}
	}
	return r.tables[table.Name]
}

// created says whether table is a table the change creates: one the map holds as created, or the
// table of a plain create the change runs after a do body made its name unknown, which holds where
// the map holds no other table of its last name; never a name a do body left unknown.
func (r *addedRule) created(table RelationName) bool {
	switch {
	case r.known.Unknown(table, r.arms):
		return false
	case r.known.Mark(table) > 0 && r.table(table).count <= 1:
		return true
	}
	return r.table(table).created
}

// baseIndex says whether an index of the base may bear index's last name, in any schema: one the
// map of indexes holds, or the name PostgreSQL gives a key constraint of a table of the base
// (ChooseIndexName: <table>_pkey, or <table>, its columns and _key or _excl), whose columns the
// check does not read. A placeholder may name any.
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
// creates, and no index of the base bears its last name.
func (r *addedRule) changeIndex(index RelationName) bool {
	return slices.ContainsFunc(r.built, index.Same) && !r.baseIndex(index) && !r.known.Unknown(index, r.arms)
}

// remove takes one table of the last name of table away; the map keeps what it held of the others,
// which can only leave a name the change created read as the base's.
func (r *addedRule) remove(table RelationName) {
	switch held := r.table(table); {
	case held.count == 1:
		delete(r.tables, table.Name)
	case held.count > 1:
		held.count--
		r.tables[table.Name] = held
	}
}

// holdBase makes table, which the change created, a table of the base once a table of the base
// joins its tree as a partition or an inheritance child, as a rename makes the new name the base's:
// a build on it reaches the base table's rows.
func (r *addedRule) holdBase(table RelationName) {
	if held, ok := r.tables[table.Name]; ok && table.Known() {
		held.created = false
		r.tables[table.Name] = held
	}
}

func (r *addedRule) refuse(format string, args ...any) {
	r.refusals = append(r.refusals, fmt.Errorf(format, args...))
}

// read judges each statement of migration, which head adds: the statements its text runs, then
// those of the bodies of the functions it calls, each under the waiver that stands before it. A do
// body's statement other than a data statement is judged at its point and then leaves the names it
// touches unknown, unfollowed, and a loop's such statement leaves them unknown from the loop's
// start (NameEffect); an unknown name is a table of the base.
func (r *addedRule) read(head []Migration, migration Migration) {
	text := migration.SQL
	tokens, err := significantTokens(text)
	if err != nil {
		r.refuse("%s is a text the statement reader refuses, so no check can judge what it runs: %v", migration.Name, err)
		return
	}
	var define func(RelationName) []CreateFunction
	end := 0
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			waived := waiverIn(text[end:tokens[from].start])
			reader := effectsReader()
			if err := reader.readTokens(text, tokens[from:to]); err != nil {
				r.refuse("%s is a text the statement reader refuses, so no check can judge what it runs: %v", migration.Name, err)
				return
			}
			effects := reader.nameEffects()
			r.known.NextText()
			for i, st := range reader.statements {
				st = r.shadows.Read(st, effects[i].Template)
				r.known.Apply(effects[i])
				r.arms, r.follow = effects[i].Arms, !effects[i].Unfollowed
				if rename, ok := st.(RenameRelation); ok && r.follow {
					r.known.Carry(rename.Relation, rename.To, r.arms)
				}
				if effects[i].Recreates == nil || effects[i].Arms == nil {
					r.judge(migration.Name, st, waived)
				}
				r.known.Settle(effects[i])
				r.shadows.Note(st)
			}
			r.arms, r.follow = nil, true
			if len(reader.calls) > 0 {
				if define == nil {
					define = DefinedBelow(head, migration.Version)
				}
				followed, err := FollowCalls(reader.calls, define)
				if err != nil {
					r.refuse("%s: no check can follow what it calls: %v", migration.Name, err)
				}
				for _, f := range followed {
					st := r.shadows.Read(f.Statement, f.Template)
					r.judge(migration.Name+" calls "+qualifiedName(f.Function)+", whose body", st, waived)
					r.shadows.Note(st)
				}
			}
		}
		if to < len(tokens) {
			end = tokens[to].end
		}
		from = to + 1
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

// judge holds st, a statement of at (an added migration, or the body of a function it calls), to
// CheckAdded's rule, and keeps the map and the built indexes as st changes them where it follows st
// (addedRule.follow).
func (r *addedRule) judge(at string, st Statement, waived bool) {
	if RefusedAtAnySize(st) {
		r.refuseAtAnySize(at, st)
		return
	}
	switch s := st.(type) {
	case CreateTable:
		if r.follow {
			r.create(s, true)
		}
	case CreateFunction:
		forms, err := DefinitionRefusals(s)
		switch {
		case err != nil:
			r.refuse("%s defines the function %s, whose body the statement reader refuses, so no check can judge what it runs: %v", at, qualifiedName(s.Name), err)
		case len(forms) > 0:
			r.refuse("%s defines the function %s, whose body runs %s, which CI and the guard refuse in a body at any size: a body runs data statements alone (row writes, reads, truncate and lock), whether or not anything calls it, since a trigger or a default may run it on a table no check judged and each reads its branches and loops as one straight line; %s", at, qualifiedName(s.Name), strings.Join(forms, ", "), definitionRoute)
		}
	case NoTable:
		if s.DropKind == DropTable && r.follow {
			for _, table := range s.Dropped {
				r.remove(table)
			}
		}
	case TableStatement:
		if s.RenamedTo != "" && r.follow && r.baseIndex(RelationName{Name: s.Constraint}) {
			r.indexes[s.RenamedTo] = true
		}
	case RenameRelation:
		if !r.follow {
			break
		}
		if table := r.table(s.Relation); table.count == 1 {
			r.remove(s.Relation)
			if s.To.Known() {
				r.add(s.To.Name, table)
			}
		}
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
			if r.follow {
				r.built = slices.DeleteFunc(r.built, index.Same)
			}
		}
	case IndexBuildStatement:
		if r.follow {
			r.built = slices.DeleteFunc(r.built, s.Index.Same)
		}
		switch {
		case r.created(s.Table):
			if s.Index.Known() && r.follow {
				r.built = append(r.built, s.Index)
			}
		case !s.Concurrent && s.Unique && !(s.Only && r.table(s.Table).partitioned):
			if !waived {
				r.refuse("%s runs %s, a table of its base: %s", at, buildForm(s), uniqueBuildRoute)
			}
		case !s.Concurrent && !(s.Only && r.table(s.Table).partitioned):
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
		if r.created(s.Table) {
			break
		}
		if column.Unique && !waived {
			r.refuse("%s adds the column %s with an inline unique to %s, a table of its base: %s", at, column.Name, tableName(s.Table), uniqueBuildRoute)
			break
		}
		if form := cmp.Or(columnRewrite(column), r.shadowedColumn(column)); form != "" && !waived {
			r.refuse("%s runs add column %s %s on %s, a table of its base: %s", at, column.Name, form, tableName(s.Table), reviewedRoute)
		}
	case ReindexTable:
		if !r.created(s.Table) {
			r.refuse("%s runs reindex table %s, a table of its base: %s", at, tableName(s.Table), reindexBuildRoute)
		}
	case ReindexIndex:
		if !r.changeIndex(s.Index) {
			r.refuse("%s runs reindex index %s, which is no index the change alone built by that name on a table it creates, so an index of a table of its base: %s", at, qualifiedName(s.Index), reindexBuildRoute)
		}
	case TableRewrite:
		if !r.created(s.Table) && !waived {
			r.refuse("%s runs %s on %s, a table of its base: %s", at, s.Kind, tableName(s.Table), reviewedRoute)
		}
	case AlterColumnType:
		if !r.created(s.Table) && !waived {
			r.refuse("%s runs alter column %s type %s on %s, a table of its base: %s", at, s.Column, s.Type, tableName(s.Table), reviewedRoute)
		}
	case ClusterTable:
		if !r.created(s.Table) && !waived {
			r.refuse("%s runs cluster on %s, a table of its base: %s", at, tableName(s.Table), reviewedRoute)
		}
	case AttachPartition:
		if !r.created(s.Partition) {
			r.holdBase(s.Table)
			if !waived {
				r.refuse("%s attaches to %s the partition %s, a table of its base: %s", at, tableName(s.Table), tableName(s.Partition), reviewedRoute)
			}
		}
	case UnclassifiedAlter:
		if s.Inherits != (RelationName{}) && !r.created(s.Table) {
			r.holdBase(s.Inherits)
		}
	case AlterIndexOther:
		if !r.changeIndex(s.Index) && !waived {
			r.refuse("%s runs alter index %s, which is no index the change alone built on a table it creates, so an index of a table of its base: %s", at, qualifiedName(s.Index), reviewedRoute)
		}
	}
}

// refuseAtAnySize refuses st, a kind RefusedAtAnySize names, which no waiver admits.
func (r *addedRule) refuseAtAnySize(at string, st Statement) {
	switch s := st.(type) {
	case Unclassified:
		r.refuse("%s runs %q, a statement the reader does not know, which the guard refuses at any size: no waiver admits it; classify the head in pgmigrate's statement reader, with its libpg_query row (TestReadStatementsReadsEachMigrationAsLibpgQueryDoes)", at, s.Head)
	case AlterTypeAttribute:
		r.refuse("%s runs alter type %s with an attribute change, which rewrites each table with a column of the type, and which the guard refuses at any size: %s", at, qualifiedName(s.Type), typeRoute)
	case DynamicSQL:
		if s.Format != "" {
			r.refuse("%s runs through a dynamic execute a `format` template that %s, a function named `format` outside `pg_catalog`, may run in place of `pg_catalog.format`, so the reader cannot read the SQL it runs, which the guard refuses at any size: no waiver admits it; %s", at, s.Format, readableSQLRoute)
			return
		}
		r.refuse("%s runs through a dynamic execute SQL the reader cannot read, which the guard refuses at any size: no waiver admits it; %s", at, readableSQLRoute)
	case PlaceholderConstraint:
		r.refuse("%s runs alter table %s add constraint %s %s, a template whose %s stands for the whole constraint, so no check can tell whether it builds an index, which the guard refuses at any size: %s",
			at, qualifiedName(s.Table), s.Name, s.Placeholder, s.Placeholder, constraintRoute)
	case RenameFunction:
		r.refuse("%s renames or moves the function %s to %s, so a call by the new name would run a body no check reads, which the guard refuses at any size: %s", at, qualifiedName(s.Function), qualifiedName(s.To), renameRoute)
	case RenameSchema:
		r.refuse("%s renames the schema %s to %s, so a call qualified by the new name would run a body no check reads, which the guard refuses at any size: %s", at, s.Schema, s.To, schemaRenameRoute)
	default:
		r.refuse("%s runs %T, which the guard refuses at any size: no waiver admits it", at, st)
	}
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

// prefixed is s after prefix, or "" where s is empty.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// shadowedColumn is why CheckAdded cannot read what an added column's names resolve to, else "":
// its type, neither a keyword type nor written pg_catalog-qualified, is a pg_catalog type's name
// under which the base or the change holds a type, a domain or a table outside pg_catalog, or its
// default calls a function of a name the base or the change defines outside pg_catalog
// (Shadows). CheckAdded reads no catalog, so a name with no pg_catalog twin is judged as the text
// says, and a default calling another function than now, statement_timestamp and
// transaction_timestamp is refused already (columnRewrite).
func (r *addedRule) shadowedColumn(column AddedColumn) string {
	typ := strings.TrimSuffix(column.Type, "[]")
	if shadow := r.shadows.Types[typ]; shadow != "" && !column.Catalog && catalogTypes[typ] {
		return "of the type " + typ + ", which may name " + shadow + ", a type outside `pg_catalog`,"
	}
	for _, call := range column.DefaultCalls {
		if shadow := r.shadows.Functions[call]; shadow != "" {
			return "with a default that calls " + call + ", which may name " + shadow + ", a function outside `pg_catalog`,"
		}
	}
	return ""
}

// catalogTypes are the names of PostgreSQL 18's pg_catalog base, range and multirange types, array
// types left out (TestCheckAddedKnowsTheServersCatalogTypeNames).
var catalogTypes = map[string]bool{
	"aclitem": true, "bit": true, "bool": true, "box": true, "bpchar": true, "bytea": true, "char": true, "cid": true, "cidr": true,
	"circle": true, "date": true, "datemultirange": true, "daterange": true, "float4": true, "float8": true, "gtsvector": true,
	"inet": true, "int2": true, "int2vector": true, "int4": true, "int4multirange": true, "int4range": true, "int8": true,
	"int8multirange": true, "int8range": true, "interval": true, "json": true, "jsonb": true, "jsonpath": true, "line": true,
	"lseg": true, "macaddr": true, "macaddr8": true, "money": true, "name": true, "numeric": true, "nummultirange": true,
	"numrange": true, "oid": true, "oidvector": true, "path": true, "pg_brin_bloom_summary": true,
	"pg_brin_minmax_multi_summary": true, "pg_dependencies": true, "pg_lsn": true, "pg_mcv_list": true, "pg_ndistinct": true,
	"pg_node_tree": true, "pg_snapshot": true, "point": true, "polygon": true, "refcursor": true, "regclass": true,
	"regcollation": true, "regconfig": true, "regdictionary": true, "regnamespace": true, "regoper": true, "regoperator": true,
	"regproc": true, "regprocedure": true, "regrole": true, "regtype": true, "text": true, "tid": true, "time": true,
	"timestamp": true, "timestamptz": true, "timetz": true, "tsmultirange": true, "tsquery": true, "tsrange": true,
	"tstzmultirange": true, "tstzrange": true, "tsvector": true, "txid_snapshot": true, "uuid": true, "varbit": true,
	"varchar": true, "xid": true, "xid8": true, "xml": true,
}
