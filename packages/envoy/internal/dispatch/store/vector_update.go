package store

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const vectorUpdateVersion = 20261220063613

const (
	vectorUpdate             = "\n  alter extension vector update to '0.8.7';\n"
	vectorUpdateWhereAllowed = "\n  begin" + vectorUpdate + "  exception when insufficient_privilege then null;\n  end;\n"
)

// withVectorUpdateWhereAllowed lets the one migration that updates the extension vector succeed for
// a login that may not update it. Every query runs on the older version, so such a database keeps
// the version it holds, and the migration is recorded with its file's own checksum.
func withVectorUpdateWhereAllowed(migrations []pgmigrate.Migration) []pgmigrate.Migration {
	at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == vectorUpdateVersion })
	if at < 0 {
		return migrations
	}
	allowed := slices.Clone(migrations)
	allowed[at].SQL = strings.Replace(allowed[at].SQL, vectorUpdate, vectorUpdateWhereAllowed, 1)
	return allowed
}
