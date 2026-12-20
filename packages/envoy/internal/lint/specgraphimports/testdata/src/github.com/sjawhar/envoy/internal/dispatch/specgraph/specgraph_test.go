package specgraph

import (
	"testing"

	"github.com/jackc/pgx/v5" // allowed: a test file's import is no part of what specgraph's callers link
)

func TestTheGraphIsLogicOverBytes(t *testing.T) {
	var conn pgx.Conn
	_ = conn
}
