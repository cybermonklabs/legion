package inbox

import "context"

// StatementForTest is the one statement Read sends for r, and its arguments.
func StatementForTest(ctx context.Context, r Request) (string, []any, error) {
	built, err := build(ctx, r)
	return built.text, built.args, err
}
