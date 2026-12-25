package api

import "context"

// judgeSteps sends a statement of each row on the pool.
func (s *server) judgeSteps(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := readHeldOrOpen(ctx, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepRows(ctx, step.key == ""); err != nil {
		return nil, err
	}
	if err := touchByKey(ctx, step.key); err != nil {
		return nil, err
	}
	if err := readFedLocal(ctx, step.key); err != nil {
		return nil, err
	}
	if err := countSteps(ctx); err != nil {
		return nil, err
	}
	if err := countDrafts(ctx); err != nil {
		return nil, err
	}
	if err := countOrAudit(ctx, step.key == ""); err != nil {
		return nil, err
	}
	if err := countJobs(ctx); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeDraftTransaction(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

// A local that only ever holds constants, each a read.
func readHeldOrOpen(ctx context.Context, held bool) error {
	query := `select key from steps where held`
	if !held {
		query = `select key from steps where not held`
	}
	_, err := sharedPool.Exec(ctx, query)
	return err
}

// A function's result that only ever holds constants, each a read.
func readStepRows(ctx context.Context, held bool) error {
	_, err := sharedPool.Exec(ctx, stepRowsStatement(held))
	return err
}

func stepRowsStatement(held bool) string {
	if held {
		return `select key from steps where held`
	}
	statement := `select key from steps`
	return statement
}

// A local that only ever holds constants, one of them a write.
func touchByKey(ctx context.Context, key string) error {
	statement := `select 1 from steps where key = $1`
	if key == "" {
		statement = `update steps set seen_at = now() where key = $1`
	}
	_, err := sharedPool.Exec(ctx, statement, key)
	return err
}

// A local a call's result feeds, built from the step's key.
func readFedLocal(ctx context.Context, key string) error {
	query := `select 1 from steps`
	if key != "" {
		query = stepQuery(key)
	}
	_, err := sharedPool.Exec(ctx, query)
	return err
}

func stepQuery(key string) string {
	return `select 1 from steps where key = '` + key + `'`
}

const (
	stepsTable  = "steps"
	draftsTable = "drafts"
)

// A statement built at run time from a constant table, which its entry pins.
func countSteps(ctx context.Context) error {
	_, err := sharedPool.Exec(ctx, countStatement(stepsTable))
	return err
}

// A statement built at run time from a constant table, which its entry pins as code that has
// since changed.
func countDrafts(ctx context.Context) error {
	_, err := sharedPool.Exec(ctx, countStatement(draftsTable))
	return err
}

func countStatement(table string) string {
	return "select count(*) from " + table
}

// A statement built at run time whose builder holds a write among its pieces.
func countOrAudit(ctx context.Context, audit bool) error {
	_, err := sharedPool.Exec(ctx, auditStatement(stepsTable, audit))
	return err
}

func auditStatement(table string, audit bool) string {
	if audit {
		return "insert into audits (name) select '" + table + "'"
	}
	return "select count(*) from " + table
}

const jobsTable = "jobs"

// A statement built at run time by a builder that returns another builder's results, which its
// entry pins.
func countJobs(ctx context.Context) error {
	statement, err := jobsStatement()
	if err != nil {
		return err
	}
	_, err = sharedPool.Exec(ctx, statement)
	return err
}

func jobsStatement() (string, error) {
	return checkedCountStatement(jobsTable)
}

func checkedCountStatement(table string) (string, error) {
	if table == "" {
		return "", context.Canceled
	}
	return "select count(*) from " + table, nil
}
