package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TextAges is, for what each block of the versions of a document after Before and below Version shows,
// the version it has stood since, and what each block of Version itself shows. Nothing writes into the
// maps of one that ReadTextAges answered, so two passes may read it at once.
type TextAges struct {
	Before, Version int
	Schema          pmdoc.Schema
	writer          int
	since           map[string]textAge
	text            string
	sums            map[blockPlace]string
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
// that a later pass goes on from the ages of an earlier one. markdown is the text of version. Ages of
// another Before or Schema, of another codec, or of a later version than the one asked for, say nothing
// of it, and it reads from before again. It reads one version for each statement, because the time to
// parse one would count toward the bound of a statement that streams them.
func ReadTextAges(ctx context.Context, q store.Queryer, codec doctext.Codec, form versions.Form, artifactID string, before, version int, markdown string, earlier TextAges) (TextAges, error) {
	ages := TextAges{Before: before, Version: version, Schema: pmdoc.ServedSchema(), writer: codec.Writer(), text: markdown}
	sameReader := earlier.Schema == ages.Schema && earlier.writer == ages.writer
	last := before
	if sameReader && earlier.Before == before && earlier.Version > before && earlier.Version <= version {
		ages.since, last = earlier.since, earlier.Version-1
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
		held, err := blockSums(ctx, codec, stored)
		if err != nil {
			return TextAges{}, fmt.Errorf("read the blocks of version %d of %s: %w", number, artifactID, err)
		}
		since := make(map[string]textAge, len(held))
		for _, sum := range held {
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
	switch {
	case len(ages.since) == 0:
	case sameReader && earlier.sums != nil && earlier.text == markdown:
		ages.sums = earlier.sums
	default:
		var err error
		if ages.sums, err = blockSums(ctx, codec, versions.Stored{Text: markdown}); err != nil {
			return TextAges{}, fmt.Errorf("read the blocks of version %d of %s: %w", version, artifactID, err)
		}
	}
	return ages, nil
}

func (a TextAges) textSince(version int, versionAt time.Time, places []blockPlace) ([]int32, []time.Time) {
	since := make([]int32, len(places))
	at := make([]time.Time, len(places))
	for index, place := range places {
		since[index], at[index] = int32(version), versionAt
		if age, stood := a.since[a.sums[place]]; stood {
			since[index], at[index] = age.version, age.at
		}
	}
	return since, at
}
