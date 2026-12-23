package texttrees

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ReadStatementForTest is the name a read of stored trees sends its statement by (readSlice), as
// a test that traces a pool sees that statement sent, in its batch or in the transaction that
// prepares it.
const ReadStatementForTest = readKeysStatement

// PrepareReadForTest prepares on conn the statements a read of stored trees sends by name and
// marks conn prepared, as the read's first transaction on a connection does (prepareSliceNames),
// so a test that counts what a request sends counts the read's one batch whichever connection of
// its pool the request takes. It prepares them under no bound.
func PrepareReadForTest(ctx context.Context, conn *pgx.Conn) error {
	return prepareSliceNames(ctx, conn)
}
