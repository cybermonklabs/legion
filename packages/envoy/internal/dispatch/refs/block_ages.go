package refs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TextAges is, for each block text of the versions of a document after Before and below Version,
// the version it has stood since. Nothing writes into the map of one that ReadTextAges answered,
// so two passes may read it at once.
type TextAges struct {
	Before, Version int
	// Schema is the block schema that spelled the texts.
	Schema pmdoc.Schema
	since  map[[sha256.Size]byte]textAge
}

type textAge struct {
	version int32
	at      time.Time
}

// ErrTextAgesMoved says that ages were read of other versions than those the index asks for: a
// pass indexed another version since.
var ErrTextAgesMoved = errors.New("refs: the ages of the block texts are of another version")

func LatestIndexedBelow(ctx context.Context, q store.Queryer, artifactID string, version int) (int, error) {
	var before int
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0) from document_indexed_versions
		where artifact_id = $1 and version < $2
	`, artifactID, version).Scan(&before); err != nil {
		return 0, fmt.Errorf("read the latest version of %s indexed before %d: %w", artifactID, version, err)
	}
	return before, nil
}

// ReadTextAges answers what textSince answers of the same versions, read from the lowest up, so
// that a later pass goes on from the ages of an earlier one. Ages of another Before or Schema, or of a
// later version than the one asked for, say nothing of it, and it reads from before again. It reads one
// version for each statement, because the time to parse one would count toward the bound of a
// statement that streams them.
func ReadTextAges(ctx context.Context, q store.Queryer, form versions.Form, artifactID string, before, version int, earlier TextAges) (TextAges, error) {
	ages := TextAges{Before: before, Version: version, Schema: pmdoc.ServedSchema()}
	last := earlier.ReadThrough(before, version)
	if last > before {
		ages.since = earlier.since
	}
	read := `
		select v.number, ` + form.TextOf("v") + `, coalesce(` + form.SchemaVersionOf("v") + `, 0), v.created_at
		from artifact_versions v
		where v.artifact_id = $1::uuid and v.number > $2 and v.number < $3 and ` + form.IsDocument("v") + `
		order by v.number
		limit 1
	`
	for last < version-1 {
		var number int32
		var stored versions.Stored
		var created time.Time
		err := q.QueryRow(ctx, read, artifactID, last, version).Scan(&number, &stored.Text, &stored.SchemaVersion, &created)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return TextAges{}, fmt.Errorf("read a version of %s no pass indexed before %d: %w", artifactID, version, err)
		}
		held := versionBlockTexts(stored)
		since := make(map[[sha256.Size]byte]textAge, len(held))
		for body := range held {
			sum := sha256.Sum256([]byte(body))
			age, stood := ages.since[sum]
			if !stood {
				age = textAge{version: number, at: created}
			}
			since[sum] = age
		}
		ages.since, last = since, int(number)
		if err := ctx.Err(); err != nil {
			return TextAges{}, err
		}
	}
	return ages, nil
}

// ReadThrough answers the version from which a read of the ages after before and below version goes on with a:
// before itself where a says nothing of them.
func (a TextAges) ReadThrough(before, version int) int {
	if a.Schema == pmdoc.ServedSchema() && a.Before == before && a.Version > before && a.Version <= version {
		return a.Version - 1
	}
	return before
}

func (a TextAges) textSince(version int, versionAt time.Time, bodies []*string) ([]int32, []time.Time) {
	since := make([]int32, len(bodies))
	at := make([]time.Time, len(bodies))
	for index, body := range bodies {
		since[index], at[index] = int32(version), versionAt
		if age, stood := a.since[sha256.Sum256([]byte(*body))]; stood {
			since[index], at[index] = age.version, age.at
		}
	}
	return since, at
}
