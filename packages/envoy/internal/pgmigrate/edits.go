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
	// ReplacesRule is the chain of replaces lines and the -- pgmigrate:supersedes lines: a head
	// file that differs from the base's begins its replaces lines with the base's chain, so every
	// database the base accepts boots on the head, and holds the base's supersedes lines as the base
	// has them, each line byte for byte, in their order, wherever it stands: a database the base
	// migrated skipped or applied each migration as the base's lines say, while a fresh database
	// reads the head's, so a changed line can make the two differ, which no replaces line mends.
	// The broker's store keeps it.
	ReplacesRule EditRule = iota
	// StatementRule holds the statements and the directive lines of a landed migration as the base
	// has them, then the chain: a database that applied the base's text keeps what that text made,
	// while a fresh database applies the head's, so a head that changes a statement, or a directive
	// line compared byte for byte, a supersedes line among them, can make the two differ, which no
	// replaces line mends. The change is a new migration, which names the landed one in a
	// -- pgmigrate:supersedes line where a database must not run the landed text. The rule holds
	// the exact text, so no one has to judge whether an edit changes what a database does. An edit
	// of a comment or of the space between tokens that leaves every directive line as it is, on the
	// same line, passes with its replaces lines. Dispatch's store takes it.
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
// with the head's file of the same version, under which rule, and how each compared.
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
	// under StatementRule, or a supersedes line of it, under ReplacesRule; each whose head file a
	// database the base accepts refuses, or that does not keep a line of the base's chain at its
	// place in it; and each the head no longer has a file of the version for.
	Refusals []error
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
// rule is the store's (EditRule). Under ReplacesRule a head file that differs from the base's
// must also hold the base's -- pgmigrate:supersedes lines, each byte for byte, in their order,
// wherever it stands (supersedesDifference), or it is refused before the chain is read, whatever
// replaces lines it holds, naming the file, the line, and the supersedes line that differs, with
// the base's where it has one, and asking to leave the file as the base has it: a database the
// base migrated skipped or applied each migration as the base's lines say, and records which,
// while a fresh database would read the head's. Under StatementRule a head file that differs from
// the base's must also hold the base's statements, token for token as Postgres reads them, and
// its -- pgmigrate: directive lines, a supersedes line among them, byte for byte on the same lines
// (landedDifference), or it is refused before the chain is read, naming the file, the line, and
// the token or directive line that differs, with the base's where it has one, and asking for a
// new migration: no replaces line is offered as the remedy, since a database that applied the
// base's text would keep what that text made. For a landed migration a database must not run, the
// refusal names the supersedes line to write in the new migration: a database that has not
// applied the base's text then skips it, while one that applied it keeps it, so the new
// migration's text must hold on both. Where Load would refuse that line, since the base's file
// supersedes another or another file of the base already supersedes it, the refusal says so
// instead, naming that file (supersedeRemedy). Under either rule a file of a version the base
// does not hold is not compared, so a new migration that supersedes a landed one passes.
func CheckEdits(store string, rule EditRule, base, head []Migration) *EditCheck {
	byVersion := make(map[int]Migration, len(head))
	for _, migration := range head {
		byVersion[migration.Version] = migration
	}
	check := &EditCheck{Store: store, Rule: rule, Compared: len(base)}
	for _, file := range base {
		first := file.RecordedIdentity()
		migration, ok := byVersion[file.Version]
		chain := brokenChain(file, migration)
		// Only a head file whose text differs from the base's can differ in a token, a directive
		// line or a supersedes line, so a file the head keeps is not scanned.
		var landed error
		if ok && migration.Checksum != file.Checksum {
			landed = landedRefusal(rule, base, file, migration)
		}
		switch {
		case !ok:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"the base holds %s and this head has no migration of version %d: every database that ran it keeps a version no file of this head names; keep the file",
				file.Identity(), file.Version))
		case migration.Identity() == file.Identity():
			check.Unchanged++
		case landed != nil:
			check.Refusals = append(check.Refusals, landed)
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

// landedRefusal is rule's refusal of head, this head's file of the version of file, a migration of
// the base's set base, whose text differs from file's, before the chain is read, or nil where rule
// makes none. Under StatementRule it refuses a changed statement or directive line
// (landedDifference) and asks for a new migration, with what supersedeRemedy says of superseding
// file; under ReplacesRule it refuses a changed supersedes line (supersedesDifference). No replaces
// line is offered as the remedy of either, since a database the base migrated keeps what it did.
func landedRefusal(rule EditRule, base []Migration, file, head Migration) error {
	switch rule {
	case StatementRule:
		if difference, changed := landedDifference(file, head); changed {
			return fmt.Errorf(
				"%s; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration; %s",
				difference, supersedeRemedy(base, file))
		}
	case ReplacesRule:
		if difference, changed := supersedesDifference(file, head); changed {
			return fmt.Errorf(
				"%s; a database the base migrated skipped or applied each migration as the base's supersedes lines say, and records which, while a fresh database would skip or apply each as this head's say, and no replaces line makes the two agree: leave the file as the base has it; a supersedes line goes only in a new migration",
				difference)
		}
	}
	return nil
}

// supersedeRemedy is what the statement rule's refusal says of superseding file, a migration of the
// base's set base, for a database that must not run file's text: the -- pgmigrate:supersedes line
// to write in the new migration, where Load would accept it, or why no such line can name file.
// Load refuses a line that names a migration that supersedes another, and one that names a
// migration another file already supersedes (checkSupersedes). Load gave base, so file is at most
// one of the two.
func supersedeRemedy(base []Migration, file Migration) string {
	if file.Supersedes != nil {
		return fmt.Sprintf(
			"no %s%s line can name the base's file, since it supersedes %s: a database that applied %s and skipped the base's file would keep data that only the base's text moves",
			directivePrefix, supersedesDirective, file.Supersedes.Name, file.Supersedes.Name)
	}
	if superseding, ok := SupersededBy(base, file); ok {
		return fmt.Sprintf(
			"no %s%s line can name the base's file, since %s supersedes it already: a runner skips a superseded migration for the one migration that moves its data",
			directivePrefix, supersedesDirective, superseding.Name)
	}
	return fmt.Sprintf(
		"where a database must not run the base's text, give the new migration the line %s%s %s: a database that has not applied the base's text then skips it, while one that applied it keeps what it made, so the new migration's text must hold on both",
		directivePrefix, supersedesDirective, file.Identity())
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
// compared no file says so: it saw nothing, which is no pass.
func (c *EditCheck) Write(w io.Writer) {
	if c.Compared == 0 {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: NOTHING COMPARED: the base holds no forward migration of this store\n", c.Store, c.Rule)
		return
	}
	_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: compared the %d migrations the base holds: %d unchanged, %d edited accepting what the base records, %d refused\n",
		c.Store, c.Rule, c.Compared, c.Unchanged, c.Declared, len(c.Refusals))
	for _, refusal := range c.Refusals {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: REFUSED %v\n", c.Store, c.Rule, refusal)
	}
}
