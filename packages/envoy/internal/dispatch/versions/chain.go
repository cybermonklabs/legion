package versions

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrRewriteUnread is WriteChain's refusal of a version that does not read back as the text it
// wrote. It is not ErrCorruptVersion, which names a version that was already corrupt when read.
var ErrRewriteUnread = errors.New("a rewritten document version does not read back as written")

// ChainVersion is one stored version of a document as ReadChain read it: its row, whether it is
// stored as a delta on its recorded base, and its text, or in Err the reader's refusal of it.
type ChainVersion struct {
	Stored
	ID    string
	Delta bool
	Base  int
	Err   error
	delta string
}

const readChainQuery = `
	select v.number, v.id::text, coalesce(v.markdown is null and f.text_form = 2, false), f.delta_base, coalesce(f.delta::text, '')
	  from artifact_versions v
	  left join public.artifact_version_forms f on f.version_id = v.id
	 where v.artifact_id = $1::uuid
	 order by v.number`

// ReadChain reads each version of a document in number order, before any of them is rewritten. A
// version the server's reader refuses holds that refusal in Err, so a caller tells a version that
// was unreadable before a rewrite from one the rewrite breaks. Read it outside a transaction: a
// refused read ends the transaction it runs in.
func ReadChain(ctx context.Context, q Querier, artifactID string) ([]ChainVersion, error) {
	rows, err := q.Query(ctx, readChainQuery, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the versions of document %s: %w", artifactID, err)
	}
	chain, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ChainVersion, error) {
		var version ChainVersion
		var base *int
		err := row.Scan(&version.Number, &version.ID, &version.Delta, &base, &version.delta)
		if base != nil {
			version.Base = *base
		}
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the versions of document %s: %w", artifactID, err)
	}
	numbers := make([]int, len(chain))
	for index, version := range chain {
		numbers[index] = version.Number
	}
	texts, err := HeadForm.Texts(ctx, q, artifactID, numbers)
	if err == nil {
		for index := range chain {
			chain[index].Stored = texts[chain[index].Number]
		}
		return chain, nil
	}
	if !refusedRead(err) {
		return nil, fmt.Errorf("read the texts of document %s: %w", artifactID, err)
	}
	for index := range chain {
		stored, err := Text(ctx, q, artifactID, chain[index].Number)
		switch {
		case err == nil:
			chain[index].Stored = stored
		case refusedRead(err):
			chain[index].Err = err
		default:
			return nil, fmt.Errorf("read version %d of document %s: %w", chain[index].Number, artifactID, err)
		}
	}
	return chain, nil
}

func refusedRead(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, ErrCorruptVersion) || errors.As(err, &pgErr) && pgErr.Code == "22021"
}

const (
	writeWholeVersions = `
	update artifact_versions v set markdown = written.markdown
	  from unnest($1::uuid[], $2::text[]) as written(id, markdown)
	 where v.id = written.id`
	writeDeltaVersions = `
	update public.artifact_version_forms f
	   set delta = written.delta::jsonb, text_sha256 = written.text_sha256, text_length = written.text_length
	  from unnest($1::uuid[], $2::text[], $3::bytea[], $4::integer[]) as written(id, delta, text_sha256, text_length)
	 where f.version_id = written.id`
	writeUnreadDeltas = `
	update public.artifact_version_forms f set delta = written.delta::jsonb
	  from unnest($1::uuid[], $2::text[]) as written(id, delta)
	 where f.version_id = written.id`
)

// WriteChain stores each readable version of chain, as ReadChain read it, with its new text from
// texts: a whole version holds the text, and a delta version the delta from the new text of its
// recorded base, with the text's byte length and SHA-256. Each version keeps its row, number, form,
// base, schema and renderer, and one whose text and base text are both unchanged is not written.
// Each string of a delta no read builds a text from, that of a version ReadChain could not read or
// one a whole or file version's form row holds beside it, is replaced by what insert answers, valid
// UTF-8 of any length: the version keeps the length and SHA-256 it records, which its old text
// alone matched, so it reads as unreadable as it did and holds none of its old strings. Each
// readable version then reads back as its new text, or WriteChain refuses with ErrRewriteUnread.
func WriteChain(ctx context.Context, tx pgx.Tx, artifactID string, chain []ChainVersion, texts map[int]string, insert func(string) string) error {
	read := make(map[int]ChainVersion, len(chain))
	for _, version := range chain {
		read[version.Number] = version
	}
	moved := func(number int) bool {
		version, held := read[number]
		return held && version.Err == nil && !version.File && texts[number] != version.Text
	}
	var wholeIDs, wholes, deltaIDs, deltas, unreadIDs, unread []string
	var sums [][]byte
	var lengths []int
	var readable []int
	for _, version := range chain {
		if version.File || version.Err != nil || !version.Delta {
			delta, changed, err := replaceInserts(version.delta, insert)
			if err != nil {
				return fmt.Errorf("version %d of document %s: %w", version.Number, artifactID, err)
			}
			if changed {
				unreadIDs, unread = append(unreadIDs, version.ID), append(unread, delta)
			}
		}
		if version.File || version.Err != nil {
			continue
		}
		text, held := texts[version.Number]
		if !held {
			return fmt.Errorf("no new text was given for version %d of document %s, which reads", version.Number, artifactID)
		}
		readable = append(readable, version.Number)
		if !version.Delta {
			if text != version.Text {
				wholeIDs, wholes = append(wholeIDs, version.ID), append(wholes, text)
			}
			continue
		}
		if !moved(version.Number) && !moved(version.Base) {
			continue
		}
		base, held := texts[version.Base]
		if !held || read[version.Base].Err != nil {
			return fmt.Errorf("version %d of document %s is a delta on version %d, which has no new text", version.Number, artifactID, version.Base)
		}
		sum := sha256.Sum256([]byte(text))
		deltaIDs, deltas = append(deltaIDs, version.ID), append(deltas, string(Encode(base, text)))
		sums, lengths = append(sums, sum[:]), append(lengths, len(text))
	}
	if len(wholeIDs) > 0 {
		if _, err := tx.Exec(ctx, writeWholeVersions, wholeIDs, wholes); err != nil {
			return fmt.Errorf("write the whole versions of document %s: %w", artifactID, err)
		}
	}
	if len(deltaIDs) > 0 {
		if _, err := tx.Exec(ctx, writeDeltaVersions, deltaIDs, deltas, sums, lengths); err != nil {
			return fmt.Errorf("write the delta versions of document %s: %w", artifactID, err)
		}
	}
	if len(unreadIDs) > 0 {
		if _, err := tx.Exec(ctx, writeUnreadDeltas, unreadIDs, unread); err != nil {
			return fmt.Errorf("replace the strings of the unread deltas of document %s: %w", artifactID, err)
		}
	}
	if len(wholeIDs)+len(deltaIDs) == 0 {
		return nil
	}
	back, err := HeadForm.Texts(ctx, tx, artifactID, readable)
	if err != nil {
		return fmt.Errorf("%w: document %s: %v", ErrRewriteUnread, artifactID, err)
	}
	for _, number := range readable {
		if got := back[number]; got.File || got.Text != texts[number] {
			return fmt.Errorf("%w: version %d of document %s reads %d bytes, where %d were written", ErrRewriteUnread, number, artifactID, len(got.Text), len(texts[number]))
		}
	}
	return nil
}

func replaceInserts(delta string, insert func(string) string) (string, bool, error) {
	if ops, ok := decodeDelta(delta); ok {
		mapped, changed, err := mapDeltaInserts(ops, insert)
		if err != nil || !changed {
			return delta, false, err
		}
		return string(marshalDelta(mapped)), true, nil
	}
	if delta == "" {
		return delta, false, nil
	}
	var value any
	if err := json.Unmarshal([]byte(delta), &value); err != nil {
		return "", false, fmt.Errorf("read the delta: %w", err)
	}
	changed := false
	var walk func(any) any
	walk = func(value any) any {
		switch value := value.(type) {
		case string:
			out := insert(value)
			changed = changed || out != value
			return out
		case []any:
			for index := range value {
				value[index] = walk(value[index])
			}
			return value
		case map[string]any:
			out := make(map[string]any, len(value))
			for key, element := range value {
				out[walk(key).(string)] = walk(element)
			}
			return out
		}
		return value
	}
	value = walk(value)
	if !changed {
		return delta, false, nil
	}
	out, err := json.Marshal(value)
	return string(out), true, err
}
