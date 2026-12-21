package api

import "context"

// stepTable is a table a step is read from. Every composite literal of the module sets its name
// to a constant, and no function stores into it.
type stepTable struct{ name string }

var stepTables = []stepTable{{name: "steps"}, {name: "jobs"}}

// stepKinds is a map whose literal holds only constants, which no function writes.
var stepKinds = map[string]string{"step": "steps", "job": "jobs"}

// stepRewriteKey is the key of a test's rewrite of a step read, which WithStepRewrite alone sets.
type stepRewriteKey struct{}

// WithStepRewrite is ctx with rewrite, which a test alone hands a read of the steps.
func WithStepRewrite(ctx context.Context, rewrite func(string) string) context.Context {
	return context.WithValue(ctx, stepRewriteKey{}, rewrite)
}

// readBuilt reads a step from the table a field names, from the table a map names, and through a
// test's rewrite.
func readBuilt(ctx context.Context, key string) error {
	if err := readFromTable(ctx, stepTables[0], key); err != nil {
		return err
	}
	if err := readFromKind(ctx, key); err != nil {
		return err
	}
	return readRewritten(ctx, key)
}

func readFromTable(ctx context.Context, table stepTable, key string) error {
	var held bool
	return sharedPool.QueryRow(ctx, tableRead(table), key).Scan(&held)
}

// tableRead is the read of a step from table, built at run time from its name.
func tableRead(table stepTable) string {
	return "select exists (select 1 from " + table.name + " where key = $1)"
}

func readFromKind(ctx context.Context, key string) error {
	var held bool
	return sharedPool.QueryRow(ctx, kindRead(key)).Scan(&held)
}

// kindRead is the read of the steps of kind, built at run time from the table stepKinds names.
func kindRead(kind string) string {
	return "select exists (select 1 from " + stepKinds[kind] + ")"
}

func readRewritten(ctx context.Context, key string) error {
	query := stepQuery()
	if rewrite, ok := ctx.Value(stepRewriteKey{}).(func(string) string); ok {
		query = rewrite(query)
	}
	var held bool
	return sharedPool.QueryRow(ctx, query, key).Scan(&held)
}

// stepQuery is the read readRewritten sends.
func stepQuery() string { return "select exists (select 1 from steps where key = $1)" }
