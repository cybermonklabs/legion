package inbox

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
)

// StatementForTest is the statement Read sends for r's ask half, or its thread half where threads
// is true, and its arguments.
func StatementForTest(ctx context.Context, r Request, threads bool) (string, []any, error) {
	which := askHalf
	if threads {
		which = threadHalf
	}
	built, err := statementOf(ctx, r, which)
	return built.text, built.args, err
}

// TextForTest is the record's field at, counted from the end where negative, as text, nil where
// the field is null.
func TextForTest(record Record, at int) (*string, error) {
	scanner := pgtype.NewCompositeBinaryScanner(record.types, record.raw)
	if at < 0 {
		at += scanner.FieldCount()
	}
	for index := 0; scanner.Next(); index++ {
		if index != at {
			continue
		}
		var value pgtype.Text
		if err := record.types.Scan(scanner.OID(), pgtype.BinaryFormatCode, scanner.Bytes(), &value); err != nil {
			return nil, err
		}
		if !value.Valid {
			return nil, nil
		}
		return &value.String, nil
	}
	return nil, fmt.Errorf("a record has no field %d", at)
}
