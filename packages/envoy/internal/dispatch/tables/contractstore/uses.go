package contractstore

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type Use struct {
	Source string
	Change Change
}

var psqlParameter = regexp.MustCompile(`:'[A-Za-z_][A-Za-z0-9_]*'`)
var databaseProducer = regexp.MustCompile(`^(psycopg\w*|asyncpg|pg8000)(\.|$)`)
var producerSQLStart = regexp.MustCompile(`(?i)^\s*(select|insert|update|delete|with|copy|alter|create|drop|truncate|lock|execute|call|do)\b`)
var producerSQLFragment = regexp.MustCompile(`(?is)^\s*(select(?:\s+$|\s+.+(?:\s+from\b|,\s*$))|insert\s+into\b|update\s+\S+\s+set\b|delete\s+from\b|with\s+\S+\s+as\s*\(|copy\s+\S+\s+(from|to)\b|alter\s+table\b|create\s+(table|view|function)\b|drop\s+(table|view|column)\b|truncate\s+|lock\s+table\b|execute\s+|call\s+)`)

// Uses asks the PostgreSQL tree about one target, retaining ambiguous column references and
// whole-row dependencies rather than choosing an arbitrary table for them.
func Uses(sql string, change Change) (bool, error) {
	sql = psqlParameter.ReplaceAllString(sql, "'contract_value'")
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false, err
	}
	for _, statement := range parsed.Stmts {
		if statement.Stmt.GetExecuteStmt() != nil || statement.Stmt.GetCallStmt() != nil {
			return false, fmt.Errorf("SQL-level prepared execution or procedure call has unresolved dependencies")
		}
		if block := statement.Stmt.GetDoStmt(); block != nil {
			used := false
			err := catalogstore.WalkBody(statement.Stmt, sql, func(nested string) error {
				found, err := Uses(nested, change)
				used = used || found
				return err
			}, func(tree protoreflect.Message) error {
				found, err := sqltree.UsesRelation(tree, change.Table, change.Column)
				used = used || found
				return err
			})
			if err != nil || used {
				return used, err
			}
			continue
		}
		used, err := sqltree.UsesRelation(statement.Stmt.ProtoReflect(), change.Table, change.Column)
		if err != nil || used {
			return used, err
		}
	}
	return false, nil
}

func targetIs(relation *pg.RangeVar, table string) bool {
	return relation != nil && relation.Relname == table && (relation.Schemaname == "" || relation.Schemaname == "public")
}

func SnapshotUses(snapshot Snapshot, changes []Change) ([]Use, error) {
	var uses []Use
	for name, sql := range snapshot.Views {
		for _, change := range changes {
			used, err := Uses(sql, change)
			if err != nil {
				return nil, fmt.Errorf("view %s: %w", name, err)
			}
			if used {
				uses = append(uses, Use{Source: "view " + name, Change: change})
			}
		}
	}
	for name, definition := range snapshot.Functions {
		parsed, err := pgquery.Parse(definition)
		if err != nil || len(parsed.Stmts) != 1 {
			return nil, fmt.Errorf("function %s: cannot parse definition: %v", name, err)
		}
		visit := func(sql string) error {
			for _, change := range changes {
				used, err := Uses(sql, change)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		}
		err = catalogstore.WalkBody(parsed.Stmts[0].Stmt, definition, visit, func(tree protoreflect.Message) error {
			for _, change := range changes {
				used, err := sqltree.UsesRelation(tree, change.Table, change.Column)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("function %s: %w", name, err)
		}
	}
	sortUses(uses)
	return slices.Compact(uses), nil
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
	for _, site := range artifact.Summary.Sites {
		source := fmt.Sprintf("%s:%d (%s)", site.Location.File, site.Location.Line, site.Location.Function)
		if len(site.Unknown) != 0 {
			return nil, fmt.Errorf("%s: unresolved SQL execution: %s", source, strings.Join(site.Unknown, "; "))
		}
		for _, change := range changes {
			used := false
			for _, dependency := range site.Dependencies {
				used = used || dependency.Table == change.Table && (change.Column == "" || dependency.AllColumns || slices.Contains(dependency.Columns, change.Column))
			}
			for _, sql := range site.Statements {
				found, err := Uses(sql, change)
				if err != nil {
					return nil, fmt.Errorf("%s: cannot verify %s because an operational query is incomplete or unresolved: %w", source, change.Target(), err)
				}
				if found && seedMark(site.Location.File, sql, change) {
					continue
				}
				used = used || found
			}
			if used {
				uses = append(uses, Use{Source: source, Change: change})
			}
		}
	}
	sortUses(uses)
	return slices.Compact(uses), nil
}

// ProducerUses retains every unresolved producer and caller boundary for each contraction.
func ProducerUses(repo fs.FS, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	inventory := EnumerateProducers(repo)
	var uses []Use
	var failures []error
	for _, diagnostic := range inventory.Diagnostics {
		for _, change := range changes {
			failures = append(failures, fmt.Errorf("cannot verify %s: %s", change.Target(), diagnostic))
		}
	}
	for _, site := range inventory.Sites {
		if site.Exclusion != "" {
			continue
		}
		source := fmt.Sprintf("%s:%d", site.Source, site.Line)
		for _, change := range changes {
			if site.Kind != "sql" || len(site.Unknown) != 0 {
				failures = append(failures, fmt.Errorf("%s: unsupported relevant %s producer provenance for %s: membership %s (%s); %s",
					source, site.Kind, change.Target(), site.Membership, strings.Join(site.Evidence, "; "), strings.Join(site.Unknown, "; ")))
				continue
			}
			used, err := Uses(site.SQL, change)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: unsupported relevant SQL producer for %s: %w", source, change.Target(), err))
			} else if used {
				uses = append(uses, Use{Source: site.Source, Change: change})
			}
		}
	}
	sortUses(uses)
	return slices.Compact(uses), errors.Join(failures...)
}

func sqlProducerText(text string) bool {
	if !producerSQLStart.MatchString(text) {
		return false
	}
	if producerSQLFragment.MatchString(text) {
		return true
	}
	parsed, err := pgquery.Parse(text)
	return err == nil && len(parsed.Stmts) != 0
}

func schemaInput(name string) bool {
	for _, segment := range strings.Split(name, "/") {
		if segment == "migrations" || segment == "schema" {
			return true
		}
	}
	return strings.HasSuffix(name, ".up.sql") || strings.HasSuffix(name, ".down.sql")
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
		insert := statement.Stmt.GetInsertStmt()
		if insert == nil || !targetIs(insert.Relation, change.Table) {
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
