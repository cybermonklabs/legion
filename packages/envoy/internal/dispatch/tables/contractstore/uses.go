package contractstore

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Use is one use of what a change takes away. Statement says which text a shared execution runs, and
// Composed marks text that source builds, which can use the target rather than always does. Written
// marks a text that only writes the target's name, where nothing reads it as a statement.
type Use struct {
	Source    string
	Change    Change
	Statement string
	Composed  bool
	Written   bool
}

func (use Use) String() string {
	source, verb := use.Source, "still uses"
	if use.Statement != "" {
		source += ", which runs " + use.Statement + ","
	}
	if use.Composed {
		verb = "can spell"
	}
	if use.Written {
		verb = "writes the name of"
	}
	return fmt.Sprintf("%s %s %s (%s)", source, verb, use.Change.Target(), use.Change.Kind)
}

var psqlParameter = regexp.MustCompile(`:'[A-Za-z_][A-Za-z0-9_]*'`)

// Uses asks the PostgreSQL tree about one target, retaining ambiguous column references and
// whole-row dependencies rather than choosing an arbitrary table for them.
func Uses(sql string, change Change) (bool, error) {
	uses, err := relationUses(sql)
	return err == nil && takes(uses, change), err
}

func takes(uses []sqltree.RelationUse, change Change) bool {
	return slices.ContainsFunc(uses, func(use sqltree.RelationUse) bool {
		return use.Table == change.Table && (change.Column == "" || use.AllColumns || slices.Contains(use.Columns, change.Column))
	})
}

func relationUses(sql string) ([]sqltree.RelationUse, error) {
	sql = psqlParameter.ReplaceAllString(sql, "'contract_value'")
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	var uses []sqltree.RelationUse
	add := func(tree protoreflect.Message) error {
		more, err := sqltree.RelationUses(tree)
		uses = append(uses, more...)
		return err
	}
	for _, statement := range parsed.Stmts {
		if statement.Stmt.GetCreateFunctionStmt() == nil && statement.Stmt.GetDoStmt() == nil {
			if err := add(statement.Stmt.ProtoReflect()); err != nil {
				return nil, err
			}
			continue
		}
		source := sql[statement.StmtLocation:]
		if statement.StmtLen != 0 {
			source = source[:statement.StmtLen]
		}
		if err := catalogstore.WalkBody(statement.Stmt, source, func(nested string) error {
			more, err := relationUses(nested)
			uses = append(uses, more...)
			return err
		}, add); err != nil {
			return nil, err
		}
	}
	return uses, nil
}

func targetIs(relation *pg.RangeVar, table string) bool {
	return relation != nil && relation.Relname == table && (relation.Schemaname == "" || relation.Schemaname == "public")
}

func SnapshotUses(snapshot Snapshot, changes []Change) ([]Use, error) {
	var uses []Use
	for kind, definitions := range map[string]map[string]string{"view": snapshot.Views, "function": snapshot.Functions} {
		for name, sql := range definitions {
			read, err := relationUses(sql)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", kind, name, err)
			}
			for _, change := range changes {
				if takes(read, change) {
					uses = append(uses, Use{Source: kind + " " + name, Change: change})
				}
			}
		}
	}
	sortUses(uses)
	return uses, nil
}

// ArtifactUses consumes only execution facts from verified coverage. A query that did not parse,
// an unresolved receiver or a missing execution never turns into an absence of dependencies.
func ArtifactUses(artifact contractsource.Artifact, changes []Change) ([]Use, error) {
	if err := contractsource.VerifySummary(artifact.Summary, artifact.Coverage); err != nil {
		return nil, err
	}
	if len(artifact.Summary.Unknown) != 0 {
		return nil, fmt.Errorf("unresolved execution coverage: %s", strings.Join(artifact.Summary.Unknown, "; "))
	}
	var uses []Use
	var failures []error
	texts := siteTexts{composed: composedTexts{}, statements: map[string]statementUses{}}
	for _, site := range artifact.Summary.Sites {
		source := fmt.Sprintf("%s:%d (%s)", site.Location.File, site.Location.Line, site.Location.Function)
		if len(site.Unknown) != 0 {
			failures = append(failures, fmt.Errorf("%s: unresolved SQL execution: %s", source, strings.Join(site.Unknown, "; ")))
			continue
		}
		for _, change := range changes {
			found, err := texts.siteUses(site, change)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: cannot verify %s because an operational query is incomplete or unresolved: %w", source, change.Target(), err))
			}
			for _, use := range found {
				use.Source = source
				uses = append(uses, use)
			}
		}
	}
	sortUses(uses)
	return slices.Compact(uses), errors.Join(failures...)
}

// SiteUses reports whether a resolved execution can use what the change takes away.
func SiteUses(site contractsource.Site, change Change) (bool, error) {
	uses, err := siteTexts{composed: composedTexts{}, statements: map[string]statementUses{}}.siteUses(site, change)
	return len(uses) != 0, err
}

type composedTexts map[*[][]contractsource.TextPart]composedText

type composedText struct {
	reader *composedReader
	err    error
}

func (texts composedTexts) uses(rules contractsource.Composition, change Change) (bool, error) {
	if len(rules) == 0 {
		return false, fmt.Errorf("composed SQL has no text")
	}
	text, read := texts[&rules[0]]
	if !read {
		text.reader, text.err = readComposed(rules)
		texts[&rules[0]] = text
	}
	if text.err != nil && cannotSpell(rules, change.Table, text.err) {
		return false, nil
	}
	return text.err == nil && text.reader.uses(change.Table, change.Column), text.err
}

type statementUses struct {
	uses []sqltree.RelationUse
	err  error
}

type siteTexts struct {
	composed   composedTexts
	statements map[string]statementUses
}

func (texts siteTexts) statement(sql string) ([]sqltree.RelationUse, error) {
	read, known := texts.statements[sql]
	if !known {
		read.uses, read.err = relationUses(sql)
		texts.statements[sql] = read
	}
	return read.uses, read.err
}

func (texts siteTexts) siteUses(site contractsource.Site, change Change) ([]Use, error) {
	if len(site.Unknown) != 0 {
		return nil, fmt.Errorf("unresolved SQL execution: %s", strings.Join(site.Unknown, "; "))
	}
	var uses []Use
	for _, dependency := range site.Dependencies {
		if dependency.Table == change.Table && (change.Column == "" || dependency.AllColumns || slices.Contains(dependency.Columns, change.Column)) {
			uses = append(uses, Use{Change: change})
			break
		}
	}
	for _, sql := range site.Statements {
		read, err := texts.statement(sql)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", excerpt(sql), err)
		}
		if takes(read, change) && !seedMark(site.Location.File, sql, change) {
			uses = append(uses, Use{Change: change, Statement: excerpt(sql)})
		}
	}
	for _, composed := range site.Composed {
		statement := "the text that " + composed.At + " builds"
		found, err := texts.composed.uses(composed.Text, change)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", statement, err)
		}
		if found {
			uses = append(uses, Use{Change: change, Statement: statement, Composed: true})
		}
	}
	return uses, nil
}

func excerpt(sql string) string {
	words := []rune(strings.Join(strings.Fields(sql), " "))
	if len(words) > 90 {
		words = append(words[:87], []rune("...")...)
	}
	return strconv.Quote(string(words))
}

func seedMark(source, sql string, change Change) bool {
	if !strings.HasPrefix(source, "packages/envoy/cmd/dispatch-seed/") {
		return false
	}
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false
	}
	for _, statement := range parsed.Stmts {
		insert, update := statement.Stmt.GetInsertStmt(), statement.Stmt.GetUpdateStmt()
		switch {
		case insert != nil && targetIs(insert.Relation, change.Table):
		case update != nil && targetIs(update.Relation, change.Table) && len(update.FromClause) == 0:
		default:
			return false
		}
	}
	return len(parsed.Stmts) > 0 && (strings.HasSuffix(change.Table, "_fill") || strings.HasSuffix(change.Table, "_filled") || strings.HasSuffix(change.Table, "_backfill"))
}

func sortUses(uses []Use) {
	slices.SortFunc(uses, func(a, b Use) int {
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := strings.Compare(a.Change.Table, b.Change.Table); n != 0 {
			return n
		}
		return strings.Compare(a.Change.Column, b.Change.Column)
	})
}

func judged(artifact contractsource.Artifact) Judged {
	var programs []string
	for _, pattern := range artifact.Summary.Inputs.Build.Patterns {
		programs = append(programs, path.Join(ModuleRoot, pattern))
	}
	sites := map[string]bool{}
	for _, site := range artifact.Summary.Sites {
		place := fmt.Sprintf("%s:%d", site.Location.File, site.Location.Line)
		whole, seen := sites[place]
		sites[place] = len(site.Unknown) == 0 && (whole || !seen)
	}
	return Judged{Texts: judgedText(artifact), Programs: programs, Sites: sites}
}

// ModuleRoot is the directory of the module that the Go reader reads.
const ModuleRoot = "packages/envoy"

func judgedText(artifact contractsource.Artifact) string {
	seen := map[string]bool{}
	var written strings.Builder
	add := func(text string) {
		if text != "" && !seen[text] {
			seen[text] = true
			written.WriteString(text)
			written.WriteByte('\n')
		}
	}
	for _, site := range artifact.Summary.Sites {
		for _, statement := range site.Statements {
			add(statement)
		}
		for _, composed := range site.Composed {
			for _, choices := range composed.Text {
				for _, choice := range choices {
					for _, part := range choice {
						add(part.Text)
					}
				}
			}
		}
	}
	return written.String()
}
