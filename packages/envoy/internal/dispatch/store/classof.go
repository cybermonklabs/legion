package store

import (
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

//go:generate go run ./cmd/sqlfunctions

type Class = sqlclass.Class

const (
	Read        = sqlclass.Read
	Lock        = sqlclass.Lock
	Write       = sqlclass.Write
	Copy        = sqlclass.Copy
	Batch       = sqlclass.Batch
	Bookkeeping = sqlclass.Bookkeeping
)

const classCacheBound = max(4096, 2*24940)

var statementClasses = classCache{entries: make(map[string]statementClass)}

type statementClass struct {
	sqlclass.Result
	readOnlySetting string
}

type classCache struct {
	mu      sync.RWMutex
	entries map[string]statementClass
}

func (c *classCache) inspect(sql string) statementClass {
	c.mu.RLock()
	result, found := c.entries[sql]
	full := len(c.entries) == classCacheBound
	c.mu.RUnlock()
	if found {
		return result
	}
	result.Result = sqlclass.Inspect(sql, MigrationFunctionClass, nil)
	result.Class = result.SentClass()
	if result.Class == Read {
		result.readOnlySetting = asof.LeavesReadOnly(sql)
	}
	if !full {
		c.mu.Lock()
		if len(c.entries) < classCacheBound {
			c.entries[sql] = result
		}
		c.mu.Unlock()
	}
	return result
}

func ClassOf(sql string) Class { return statementClasses.inspect(sql).Class }

type TransactionControlError struct{ Command string }

func (e *TransactionControlError) Error() string {
	return fmt.Sprintf("store: transaction control %q must use the transaction API", e.Command)
}

// CheckTransactionControl refuses text transaction controls without sending the SQL.
func CheckTransactionControl(sql string) error {
	return refuseTransactionControl(sql, statementClasses.inspect(sql).Result)
}

func refuseTransactionControl(sql string, result sqlclass.Result) error {
	if result.ControlEnd != 0 {
		return &TransactionControlError{Command: sql[result.ControlStart:result.ControlEnd]}
	}
	return nil
}

func MigrationFunctionClass(name string) Class {
	if _, ok := writingSQLFunctions[name]; ok {
		return Write
	}
	if _, ok := lockingSQLFunctions[name]; ok {
		return Lock
	}
	return Read
}
