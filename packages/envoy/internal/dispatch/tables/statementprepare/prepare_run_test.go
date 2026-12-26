package statementprepare

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	pgquery "github.com/wasilibs/go-pgquery"
)

type failure struct {
	Site      sqlsites.StatementSite
	Statement int
	SQL       string
	SQLState  string
	Column    string
	Position  int32
	Cause     error
}

func (f failure) Error() string {
	return fmt.Sprintf("%s component=%d SQLSTATE=%s column=%q PostgreSQL_position=%d: %v\nSQL=%q\nsite_SQL=%q",
		SiteID(f.Site), f.Statement, f.SQLState, f.Column, f.Position, f.Cause, f.SQL, f.Site.SQL)
}

type preparationReport struct {
	Expected   []sqlsites.StatementSite
	Prepared   []sqlsites.StatementSite
	Deferred   []sqlsites.StatementSite
	Failures   []failure
	Statements int
}

func (r preparationReport) Err() error {
	failures := make([]error, 0, len(r.Failures)+1)
	for _, failure := range r.Failures {
		failures = append(failures, failure)
	}
	failures = append(failures, Compare(r.Expected, r.Prepared))
	return errors.Join(failures...)
}

func prepare(ctx context.Context, connection *pgconn.PgConn, sites []sqlsites.StatementSite) (report preparationReport) {
	for _, site := range sites {
		switch site.Status {
		case "unresolved", "unsupported":
			report.Deferred = append(report.Deferred, site)
		case "static":
			report.Expected = append(report.Expected, site)
		default:
			report.Failures = append(report.Failures, failure{Site: site, Cause: fmt.Errorf("unknown inventory status %q", site.Status)})
		}
	}
	partsBySite := make([][]component, len(report.Expected))
	var temporary []failure
	seenTemporary := make(map[string]bool)
	for index, site := range report.Expected {
		parts, err := statements(site.SQL)
		if err != nil {
			report.Failures = append(report.Failures, failure{Site: site, SQL: site.SQL, Cause: err})
			continue
		}
		partsBySite[index] = parts
		for i, part := range parts {
			if part.Temporary && !seenTemporary[part.SQL] {
				seenTemporary[part.SQL] = true
				temporary = append(temporary, failure{Site: site, Statement: i + 1, SQL: part.SQL})
			}
		}
	}
	if len(temporary) > 0 {
		_, err := connection.Exec(ctx, "begin").ReadAll()
		if err != nil {
			report.Failures = append(report.Failures, failure{Cause: fmt.Errorf("begin disposable temporary relation setup: %w", err)})
			return report
		}
		defer func() {
			if _, err := connection.Exec(ctx, "rollback").ReadAll(); err != nil {
				report.Failures = append(report.Failures, failure{Cause: fmt.Errorf("roll back disposable temporary relations: %w", err)})
			}
		}()
		for _, setup := range temporary {
			if _, err := connection.Exec(ctx, "savepoint statement_prepare_setup").ReadAll(); err != nil {
				setup.Cause = fmt.Errorf("protect temporary relation setup: %w", err)
				report.Failures = append(report.Failures, setup)
				return report
			}
			if _, err := connection.Exec(ctx, setup.SQL).ReadAll(); err != nil {
				setup.Cause = fmt.Errorf("create disposable temporary relation: %w", err)
				var postgres *pgconn.PgError
				if errors.As(err, &postgres) {
					setup.SQLState, setup.Column, setup.Position = postgres.Code, postgres.ColumnName, postgres.Position
				}
				report.Failures = append(report.Failures, setup)
				if _, err := connection.Exec(ctx, "rollback to savepoint statement_prepare_setup").ReadAll(); err != nil {
					report.Failures = append(report.Failures, failure{Cause: fmt.Errorf("recover failed temporary relation setup: %w", err)})
					return report
				}
			}
			if _, err := connection.Exec(ctx, "release savepoint statement_prepare_setup").ReadAll(); err != nil {
				report.Failures = append(report.Failures, failure{Cause: fmt.Errorf("release temporary relation setup savepoint: %w", err)})
				return report
			}
		}
		if _, err := connection.Exec(ctx, "savepoint statement_prepare_checks").ReadAll(); err != nil {
			report.Failures = append(report.Failures, failure{Cause: fmt.Errorf("protect preparation from failed statements: %w", err)})
			return report
		}
	}
	for index, site := range report.Expected {
		parts := partsBySite[index]
		if parts == nil {
			continue
		}
		complete := true
		for i, part := range parts {
			sql := part.SQL
			_, err := connection.Prepare(ctx, "", sql, nil)
			if err == nil {
				report.Statements++
				continue
			}
			complete = false
			failed := failure{Site: site, Statement: i + 1, SQL: sql, Cause: err}
			var postgres *pgconn.PgError
			if errors.As(err, &postgres) {
				failed.SQLState, failed.Column, failed.Position = postgres.Code, postgres.ColumnName, postgres.Position
			}
			report.Failures = append(report.Failures, failed)
			if len(temporary) > 0 {
				if _, err := connection.Exec(ctx, "rollback to savepoint statement_prepare_checks").ReadAll(); err != nil {
					report.Failures = append(report.Failures, failure{Site: site, Cause: fmt.Errorf("recover failed preparation: %w", err)})
					return report
				}
			}
		}
		if complete {
			report.Prepared = append(report.Prepared, site)
		}
	}
	return report
}

type component struct {
	SQL       string
	Temporary bool
}

func statements(sql string) ([]component, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return []component{{SQL: sql}}, nil
	}
	if len(tree.Stmts) == 0 {
		return nil, errors.New("static SQL contains no complete statement")
	}
	parts := make([]component, len(tree.Stmts))
	for i, statement := range tree.Stmts {
		start, end := int(statement.StmtLocation), len(sql)
		if statement.StmtLen > 0 {
			end = start + int(statement.StmtLen)
		}
		if statement.Stmt == nil || start < 0 || start >= end || end > len(sql) {
			return nil, fmt.Errorf("SQL parser returned invalid component %d bounds %d:%d for %d bytes", i+1, start, end, len(sql))
		}
		parts[i] = component{
			SQL:       sql[start:end],
			Temporary: statement.Stmt.GetCreateStmt().GetRelation().GetRelpersistence() == "t",
		}
	}
	return parts, nil
}
