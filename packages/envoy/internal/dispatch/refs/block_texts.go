package refs

import (
	"context"
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type BlockVersion struct {
	Exists         bool
	Indexed        bool
	Earliest       int
	Text           *string
	RemovedVersion int
}

func BlockTextAt(ctx context.Context, q store.Queryer, artifactID, blockID string, version int) (BlockVersion, error) {
	if version > math.MaxInt32 {
		return BlockVersion{}, nil
	}
	var read BlockVersion
	var earliest, removed *int
	if err := q.QueryRow(ctx, `
		select exists (select 1 from artifact_versions where artifact_id = $1 and number = $3),
		       exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $3),
		       (select min(version) from document_indexed_versions where artifact_id = $1),
		       `+BlockSpellingSQL("$1", "$2", "$3")+`,
		       `+removedAtSQL("$1", "$2")+`
	`, artifactID, blockID, version).Scan(&read.Exists, &read.Indexed, &earliest, &read.Text, &removed); err != nil {
		return BlockVersion{}, fmt.Errorf("read block %q of %s at version %d: %w", blockID, artifactID, version, err)
	}
	if !read.Indexed {
		read.Text = nil
	}
	if earliest != nil {
		read.Earliest = *earliest
	}
	if removed != nil {
		read.RemovedVersion = *removed
	}
	return read, nil
}

func removedAtSQL(artifact, block string) string {
	return `(select max(removal.version) from document_block_texts removal
		where removal.artifact_id = ` + artifact + ` and removal.block_id = ` + block + ` and removal.text is null)`
}

func CurrentBlockText(ctx context.Context, q store.Queryer, artifactID, blockID string) (string, error) {
	var current *string
	if err := q.QueryRow(ctx, "select "+BlockSpellingSQL("$1", "$2", ""), artifactID, blockID).Scan(&current); err != nil {
		return "", fmt.Errorf("read the text of block %q of %s: %w", blockID, artifactID, err)
	}
	if current == nil {
		return "", nil
	}
	return *current, nil
}

// BlockSpellingSQL reads the latest text or removal for one block. A changed row wins when
// both tables hold the same version. Each argument is a SQL expression, not request text.
// An empty version reads the current spelling.
func BlockSpellingSQL(artifact, block, version string) string {
	where := "b.artifact_id = " + artifact + " and b.block_id = " + block
	if version != "" {
		where += " and b.version <= " + version
	}
	return `(select latest.text from (` + spellingRows(where, "order by version desc limit 1") +
		`) latest order by latest.version desc, latest.changed desc limit 1)`
}

// BlockSpellingsAtSQL reads the latest row for each block as of a stored document version.
// Callers filter removals only after this query has selected the latest row.
func BlockSpellingsAtSQL(artifact, version, lowerPrefix string) string {
	where := "b.artifact_id = " + artifact + " and b.version <= " + version
	if lowerPrefix != "" {
		where += " and starts_with(lower(b.block_id), " + lowerPrefix + ")"
	}
	return `select distinct on (b.block_id) b.block_id, b.text from (` + spellingRows(where, "") +
		`) b order by b.block_id, b.version desc, b.changed desc`
}

func spellingRows(where, order string) string {
	return `(select b.block_id, b.version, b.text, true as changed from document_block_texts b where ` + where + ` ` + order + `)
		union all
		(select b.block_id, b.version, b.text, false as changed from document_block_spellings b where ` + where + ` ` + order + `)`
}

// RecordedBlockTextAt takes the result's digest when one is known. The exact change row and
// later indexed spellings before the next change can prove it. A different digest cannot
// borrow that change's text merely because its version number matches.
func RecordedBlockTextAt(ctx context.Context, q store.Queryer, artifactID, blockID string, version int, digest string) (string, error) {
	if version <= 0 || version > math.MaxInt32 {
		return "", nil
	}
	var text string
	if err := q.QueryRow(ctx, `
		select coalesce((
			select t.text from document_block_texts t where t.artifact_id = $1 and t.block_id = $2 and t.version = $3
			  and exists (select 1 from artifact_versions where artifact_id = $1 and number = $3)
			  and ($4 = '' or encode(sha256(convert_to(t.text, 'UTF8')), 'hex') = $4)
		), (
			select s.text from document_block_spellings s
			join document_indexed_versions i on i.artifact_id = s.artifact_id and i.version = s.version
			join artifact_versions v on v.artifact_id = s.artifact_id and v.number = s.version
			where $4 <> '' and s.artifact_id = $1 and s.block_id = $2 and s.version >= $3
			  and exists (select 1 from artifact_versions where artifact_id = $1 and number = $3)
			  and not exists (
			    select 1 from document_block_texts t where t.artifact_id = $1 and t.block_id = $2
			      and t.version > $3 and t.version <= s.version
			  )
			  and encode(sha256(convert_to(s.text, 'UTF8')), 'hex') = $4
			order by s.version limit 1
		), '')
	`, artifactID, blockID, version, digest).Scan(&text); err != nil {
		return "", fmt.Errorf("read recorded text of block %q of %s at version %d: %w", blockID, artifactID, version, err)
	}
	return text, nil
}
