package stored

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const everyDocument = `
	select '` + documentsPart + `', id::text, hashtextextended(id::text, $1) as place, true
	from (select distinct artifact_id as id from artifact_versions) document order by place, id`

func (r *reading) readDocuments(ctx context.Context) error {
	documents, last, err := r.listInOrder(ctx, documentsPart, everyDocument)
	if err != nil {
		return err
	}
	for some := range slices.Chunk(documents, r.size.documents) {
		chosen, err := r.searchVersions(ctx, some)
		if err != nil {
			return err
		}
		for read := range slices.Chunk(chosen, r.size.versions) {
			if err := r.compareVersions(ctx, read); err != nil {
				return err
			}
		}
		last.Place = some[len(some)-1].Place
		if err := r.cameTo(last, false); err != nil {
			return err
		}
	}
	return r.cameTo(last, true)
}

// DocumentTexts is how the database holds the newest text of each document, so that a report shows which
// documents it leaves out. Documents is the sum of the three counts after it. A newest text that is
// stored as its differences from another version is read as the server reads it. A newest version that is
// a file without Markdown, such as a picture, is never read. OlderVersionsLeftOut is the versions with
// Markdown that are not the newest, not approved, and hold no question that the copies could find
// otherwise.
type DocumentTexts struct {
	Documents            int `json:"documents"`
	StoredWhole          int `json:"storedWhole"`
	StoredAsDifferences  int `json:"storedAsDifferences"`
	FilesWithoutMarkdown int `json:"filesWithoutMarkdown"`
	OlderVersionsLeftOut int `json:"olderVersionsLeftOut"`
}

type newestVersion struct {
	number          int
	document, whole bool
}

type version struct {
	Document string
	Number   int
	approved bool
	latest   bool
	asks     bool
}

var searchedVersions = `
	select v.artifact_id::text, v.number, ` + versions.IsDocument("v") + `,
		` + versions.IsWhole("v") + `, octet_length(stored.text), exists (select from artifact_reviews r where r.artifact_id = v.artifact_id and r.version = v.number and r.state = 'approved'),
		f.delta is not null,
		case when strpos(stored.text, ':::ask') > 0 or strpos(v.markdown, chr(13)) > 0 or strpos(f.delta::text, '\r') > 0
			then stored.text else '' end
	from artifact_versions v
	left join artifact_version_forms f on f.version_id = v.id and v.markdown is null
	cross join lateral (select coalesce(v.markdown, f.delta::text) as text) stored
	where v.artifact_id = any($1::uuid[])`

func (r *reading) searchVersions(ctx context.Context, documents []item) ([]version, error) {
	ids := make([]string, len(documents))
	for index, document := range documents {
		ids[index] = document.ID
	}
	var found []version
	var latest map[string]newestVersion
	var opened map[string]openings
	var rowCount, byteCount int
	if err := r.pages.Page(ctx, "search", func(ctx context.Context, tx pgx.Tx) error {
		found, latest, opened, rowCount, byteCount = nil, map[string]newestVersion{}, map[string]openings{}, 0, 0
		rows, err := tx.Query(ctx, searchedVersions, ids)
		if err != nil {
			return err
		}
		var next version
		var document, whole, difference bool
		var markdown string
		var size *int
		_, err = pgx.ForEachRow(rows, []any{&next.Document, &next.Number, &document, &whole, &size, &next.approved, &difference, &markdown}, func() error {
			rowCount++
			if size != nil {
				byteCount += *size
			}
			if next.Number > latest[next.Document].number {
				latest[next.Document] = newestVersion{next.Number, document, whole}
			}
			if !document {
				return nil
			}
			found = append(found, next)
			if difference && markdown != "" {
				added, err := addedText(markdown)
				if err != nil {
					return err
				}
				markdown = added
			}
			opened[next.Document] = opened[next.Document].with(openingsIn(markdown))
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("search the versions of %d documents: %w", len(ids), err)
	}
	r.asked.Versions.Rows += rowCount
	r.pages.Reads.Rows += rowCount
	r.pages.Reads.Bytes += byteCount
	for _, newest := range latest {
		r.texts.Documents++
		switch {
		case newest.whole:
			r.texts.StoredWhole++
		case newest.document:
			r.texts.StoredAsDifferences++
		default:
			r.texts.FilesWithoutMarkdown++
		}
	}
	for index := range found {
		version := &found[index]
		version.latest = version.Number == latest[version.Document].number
		version.asks = opened[version.Document].mayDiffer()
	}
	searched := len(found)
	found = slices.DeleteFunc(found, func(version version) bool { return !version.latest && !version.approved && !version.asks })
	r.texts.OlderVersionsLeftOut += searched - len(found)
	slices.SortFunc(found, func(a, b version) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Number, b.Number))
	})
	return found, nil
}

func addedText(difference string) (string, error) {
	var steps []any
	if err := json.Unmarshal([]byte(difference), &steps); err != nil {
		return "", errors.New("a version's stored difference is no JSON list")
	}
	var added strings.Builder
	for _, step := range steps {
		if lines, ok := step.(string); ok {
			added.WriteString(lines)
		}
	}
	return added.String(), nil
}

var versionTexts = `
	select asked.place - 1, ` + versions.TextOf("v") + `
	from unnest($1::uuid[], $2::int[]) with ordinality asked (document, number, place)
	join artifact_versions v on v.artifact_id = asked.document and v.number = asked.number`

func (r *reading) compareVersions(ctx context.Context, asked []version) error {
	documents, numbers := make([]string, len(asked)), make([]int, len(asked))
	for index, version := range asked {
		documents[index], numbers[index] = version.Document, version.Number
	}
	type text struct {
		Place    int
		Markdown string
	}
	var texts []text
	if err := r.pages.Page(ctx, "versions", func(ctx context.Context, tx pgx.Tx) (err error) {
		texts, err = queryRows(ctx, tx, pgx.RowToStructByPos[text], versionTexts, documents, numbers)
		return err
	}); err != nil {
		return fmt.Errorf("read %d versions: %w", len(asked), err)
	}
	r.pages.Reads.Rows += len(texts)
	for _, text := range texts {
		r.pages.Reads.Bytes += len(text.Markdown)
		version := asked[text.Place]
		if version.latest || version.approved {
			r.documents.Add(ctx, text.Markdown)
		}
		if version.latest {
			r.documents.CountLargeParagraphs(ctx, text.Markdown)
		}
		if version.asks {
			r.askBoth(ctx, text.Markdown, &r.asked.Versions)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}
