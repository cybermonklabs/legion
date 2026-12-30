package versions

import (
	"context"
	"errors"
	"fmt"
	"math"
)

// Cut selects bytes, rather than Unicode characters, from a stored version.
type Cut struct {
	From, Length int
}

// ErrInvalidCut reports a byte range the stored-version reader cannot represent.
var ErrInvalidCut = errors.New("versions: invalid stored text byte cut")

// TextCuts reads the selected byte ranges in input order in one statement.
func TextCuts(ctx context.Context, q Querier, artifactID string, number int, cuts []Cut) ([][]byte, error) {
	if len(cuts) == 0 {
		return nil, nil
	}
	froms, lengths := make([]int32, len(cuts)), make([]int32, len(cuts))
	for at, cut := range cuts {
		if cut.From < 0 || cut.From >= math.MaxInt32 || cut.Length < 0 || cut.Length > math.MaxInt32 {
			return nil, fmt.Errorf("%w: from %d, length %d", ErrInvalidCut, cut.From, cut.Length)
		}
		froms[at], lengths[at] = int32(cut.From), int32(cut.Length)
	}
	rows, err := q.Query(ctx, `
		with version as materialized (
			select convert_to(`+TextOf("v")+`, 'UTF8') as text
			  from artifact_versions v
			 where v.artifact_id = $1::uuid and v.number = $2
		)
		select substring(version.text from cut.from_byte + 1 for cut.length)
		  from version, unnest($3::integer[], $4::integer[]) with ordinality as cut(from_byte, length, at)
		 where version.text is not null
		 order by cut.at
	`, artifactID, number, froms, lengths)
	if err != nil {
		return nil, wrapReadError(err)
	}
	defer rows.Close()
	out := make([][]byte, 0, len(cuts))
	for rows.Next() {
		var cut []byte
		if err := rows.Scan(&cut); err != nil {
			return nil, wrapReadError(err)
		}
		out = append(out, cut)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapReadError(err)
	}
	if len(out) != 0 && len(out) != len(cuts) {
		return nil, fmt.Errorf("versions: version %d of %s answered %d of %d cuts", number, artifactID, len(out), len(cuts))
	}
	return out, nil
}

// TextSHA256Of selects the checksum of the version's text in either stored form.
func TextSHA256Of(alias string) string {
	p := colPrefix(alias)
	return "artifact_version_text_sha256(" + p + "artifact_id, " + p + "number)"
}
