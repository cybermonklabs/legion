package refs // want `^storereads: the package's source holds no read of the graph that takes a viewer, so the census could check none$`

import "context"

// Queryer is what a read issues its statements on.
type Queryer interface {
	Query(ctx context.Context, sql string) error
}

// ListOwed lists what the index owes, the server's own work.
func ListOwed(ctx context.Context, q Queryer) error { // allowed: a read that takes no acting person, which the census names
	return nil
}
