//go:build !race

package api

import (
	"slices"
	"strings"
	"testing"
)

func TestRawUseOwnersIgnoreUnrelatedByteOffsets(t *testing.T) {
	const body = `package sample
	import "github.com/jackc/pgx/v5/pgxpool"
	func retain(*pgxpool.Conn){}
	var _ = retain
	var _ = retain
	func init(){retain(new(pgxpool.Conn))}
	func init(){retain(new(pgxpool.Conn))}`
	original := rawAuditSample(t, body)
	moved := rawAuditSample(t, strings.Replace(body, "func retain", strings.Repeat("\n", 11)+"func retain", 1))
	keys := func(uses []rawUse) []string {
		var out []string
		for _, use := range uses {
			out = append(out, rawUseLabel(use.key))
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(keys(original), keys(moved)) {
		t.Errorf("byte-offset edit changed owner keys: %v / %v", keys(original), keys(moved))
	}
	owners := map[string]bool{}
	for _, use := range original {
		owners[use.key.function] = true
	}
	if len(owners) != 4 {
		t.Errorf("distinct initializers and init functions share owners: %v", owners)
	}
}
