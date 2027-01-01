package store

import (
	"fmt"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"
)

type statementClass struct {
	class       Class
	control     string
	setsModes   bool
	setsUnbound bool
	forPgx      bool
	runsBlock   bool
}

const (
	classedTextKept  = 16 << 20
	classedTextEntry = 64
)

type classCache struct {
	mu    sync.RWMutex
	kept  map[string]statementClass
	bytes int
}

var statementClasses = classCache{kept: make(map[string]statementClass)}

func (c *classCache) of(sql string) statementClass {
	c.mu.RLock()
	class, found := c.kept[sql]
	c.mu.RUnlock()
	if found {
		return class
	}
	read := sqlclass.Inspect(sql, MigrationFunctionClass)
	class = statementClass{class: read.SentClass(), control: sql[read.ControlStart:read.ControlEnd], setsModes: read.SetsModes, setsUnbound: read.SetsUnbound, forPgx: read.PreparesForPgx, runsBlock: read.RunsBlock}
	size := len(sql) + classedTextEntry
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, kept := c.kept[sql]; kept || size > classedTextKept {
		return class
	}
	if c.bytes+size > classedTextKept {
		clear(c.kept)
		c.bytes = 0
	}
	c.kept[sql] = class
	c.bytes += size
	return class
}

// TransactionControlError is a statement that begins or ends a transaction or a savepoint, sent as
// text on a Pool or on a transaction of one and refused before it is sent: the transaction would not
// know that it ended, or what a rollback undid, and one that a text begins keeps no record.
type TransactionControlError struct{ Command string }

func (e *TransactionControlError) Error() string {
	return fmt.Sprintf("store: %q is refused as text: use Begin, Commit, Rollback or RollbackAndRelease", e.Command)
}
