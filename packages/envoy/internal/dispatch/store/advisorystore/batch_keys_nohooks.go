//go:build !testhooks

package advisorystore

import "github.com/jackc/pgx/v5"

type batchKeys struct{}

func (batchKeys) none(noTake bool) bool { return noTake }

func (batchKeys) attemptOf(_ *pgx.QueuedQuery, a *attempt) *attempt { return a }

func (batchKeys) with(takes []*attempt) []*attempt { return takes }

func (k batchKeys) ofPart() partKeys { return k }

type partKeys = batchKeys

func (*sentPart) probed(queued []*pgx.QueuedQuery) []*pgx.QueuedQuery { return queued }

func (*sentPart) met(error, pgx.Rows) {}

func (partKeys) named(locks []string) []string { return locks }

func (partKeys) results(results pgx.BatchResults) pgx.BatchResults { return results }

type attemptKeys struct{}

func (attemptKeys) grants(_ string, granted bool) bool { return granted }

func (attemptKeys) mode(_ int, mode Mode) Mode { return mode }

func ownKeyRewriter(_ any, own bool) bool { return own }
