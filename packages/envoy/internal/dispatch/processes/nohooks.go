//go:build !testhooks

package processes

import "github.com/jackc/pgx/v5"

type instanceHooks struct{}

func (instanceHooks) afterFenceRowWritten() {}

func (instanceHooks) afterBeatBegun(pgx.Tx) {}
