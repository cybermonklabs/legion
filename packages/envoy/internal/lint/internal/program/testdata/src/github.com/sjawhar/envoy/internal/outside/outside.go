// Package outside holds a function the summary keeps (Send, which sends a statement on a pool)
// and each call of its body that runs code outside the module: a pool's statement and a
// transaction's, each with its SQL and the parameter it is sent on; a transaction's commit; a
// call through a value of another module's func type; a function, a value method and a pointer
// method of another module; and, at a call of a function of the module no summary keeps, what
// that function runs, an exported one of another package's through that package's Unkept and an
// unexported one of this package's through the literal it calls in place.
package outside

import (
	"context"
	"strings"
	"time"

	"example.com/pool"
	"example.com/tx"

	"github.com/sjawhar/envoy/internal/outside/helpers"
)

func Send(ctx context.Context, p *pool.Pool, t tx.Tx, cancel context.CancelFunc, stamp *tx.Stamp) {
	p.Exec(ctx, "insert into rows (id) values (1)") // want `outside example\.com/pool\.Pool\.Exec pointer method recv 1 sql "insert into rows \(id\) values \(1\)"`
	t.Exec(ctx, "select 1")                         // want `outside example\.com/tx\.Tx\.Exec interface recv 2 sql "select 1"`
	t.Commit(ctx)                                   // want `outside example\.com/tx\.Tx\.Commit interface`
	cancel()                                        // want `outside context\.CancelFunc value`
	_ = strings.ToUpper("rows")                     // want `outside strings\.ToUpper func`
	_ = stamp.Text()                                // want `outside example\.com/tx\.Stamp\.Text method`
	stamp.Set(1)                                    // want `outside example\.com/tx\.Stamp\.Set pointer method`
	_ = helpers.Getenv("HOME")                      // want `outside os\.Getenv func via helpers\.Getenv`
	_ = clock()                                     // want `outside time\.Now func via outside\.clock`
}

func clock() time.Time {
	return func() time.Time { return time.Now() }()
}
