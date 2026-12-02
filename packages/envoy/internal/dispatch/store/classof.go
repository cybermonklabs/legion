package store

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

//go:generate go run ./cmd/sqlfunctions

// Class is the effect the transaction records for a statement or batch.
type Class = sqlclass.Class

const (
	Read        = sqlclass.Read
	Lock        = sqlclass.Lock
	Write       = sqlclass.Write
	Copy        = sqlclass.Copy
	Batch       = sqlclass.Batch
	Bookkeeping = sqlclass.Bookkeeping
)

const classCacheBound = 4096

var statementClasses = classCache{entries: make(map[string]sqlclass.Result)}

type classCache struct {
	mu      sync.RWMutex
	entries map[string]sqlclass.Result
}

func (c *classCache) inspect(sql string) sqlclass.Result {
	c.mu.RLock()
	result, found := c.entries[sql]
	full := len(c.entries) == classCacheBound
	c.mu.RUnlock()
	if found {
		return result
	}
	result = sqlclass.Inspect(sql, MigrationFunctionClass, nil)
	if !full {
		c.mu.Lock()
		if len(c.entries) < classCacheBound {
			c.entries[sql] = result
		}
		c.mu.Unlock()
	}
	return result
}

// ClassOf reads the SQL text alone. It does not send a statement or parse a function body at run time.
func ClassOf(sql string) Class { return statementClasses.inspect(sql).Class }

// TransactionControlError is a transaction command sent as SQL instead of through the transaction API.
type TransactionControlError struct{ Command string }

func (e *TransactionControlError) Error() string {
	return fmt.Sprintf("store: transaction control %q must use the transaction API", e.Command)
}

// RefuseTransactionControl checks every statement in sql before any of them can be sent.
func RefuseTransactionControl(sql string) error {
	result := statementClasses.inspect(sql)
	if result.ControlEnd != 0 {
		return &TransactionControlError{Command: sql[result.ControlStart:result.ControlEnd]}
	}
	return nil
}

// MigrationFunctionClass returns the generated effect of an unqualified migration function name.
func MigrationFunctionClass(name string) Class {
	if _, ok := writingSQLFunctions[name]; ok {
		return Write
	}
	if _, ok := lockingSQLFunctions[name]; ok {
		return Lock
	}
	return Read
}

// WritingSQLFunctions gives the unqualified names of the migrations' writing functions.
func WritingSQLFunctions() []string { return slices.Sorted(maps.Keys(writingSQLFunctions)) }
