//go:build !testhooks

package refs

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type keptCountHooks struct{}

func (keptCountHooks) runBeforeCommit([]string) {}

type staleExcerptsSeams struct{}

func staleExcerptsSeamsOf(context.Context) staleExcerptsSeams { return staleExcerptsSeams{} }

func (staleExcerptsSeams) runBeforeFirstBatch(*int) {}

func (staleExcerptsSeams) runAfterOwnersLocked(pgx.Tx, []string) {}

func (staleExcerptsSeams) runAfterBatch([]string) {}

func runBeforeCountStatement(context.Context, *string, string, []string, bool) {}
