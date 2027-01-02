package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// errCopyRewriteUnread is writeCopyChain's refusal of a version that does not read back as the text it wrote.
// versions.ErrCorruptVersion names a version that was already corrupt when it was read.
var errCopyRewriteUnread = errors.New("a rewritten document version does not read back as written")

// copyChainVersion is one stored version of a document as readCopyChain read it: its row, whether it is
// stored as a delta on its recorded base, and its text, or in Err the server's refusal of it.
type copyChainVersion struct {
	versions.Stored
	ID    string
	Delta bool
	Base  int
	Err   error
	delta string
}

const readCopyChainQuery = `
	select v.number, v.id::text, coalesce(v.markdown is null and f.text_form = 2, false), f.delta_base, coalesce(f.delta::text, '')
	  from public.artifact_versions v
	  left join public.artifact_version_forms f on f.version_id = v.id
	 where v.artifact_id = $1::uuid
	 order by v.number`

// readCopyChain reads each version of a document in number order. A version that the server's reader refuses
// holds that refusal in Err, so a caller tells a version that was unreadable before a rewrite from one that the
// rewrite breaks. A refused read ends the transaction it runs in, so q is no transaction.
func readCopyChain(ctx context.Context, q versions.Querier, document string) ([]copyChainVersion, error) {
	rows, err := q.Query(ctx, readCopyChainQuery, document)
	if err != nil {
		return nil, fmt.Errorf("read the versions of document %s: %w", document, err)
	}
	chain, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyChainVersion, error) {
		var version copyChainVersion
		var base *int
		err := row.Scan(&version.Number, &version.ID, &version.Delta, &base, &version.delta)
		if base != nil {
			version.Base = *base
		}
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the versions of document %s: %w", document, err)
	}
	numbers := make([]int, len(chain))
	for index, version := range chain {
		numbers[index] = version.Number
	}
	texts, err := versions.Texts(ctx, q, document, numbers)
	if err == nil {
		for index := range chain {
			chain[index].Stored = texts[chain[index].Number]
		}
		return chain, nil
	}
	if !errors.Is(err, versions.ErrCorruptVersion) {
		return nil, fmt.Errorf("read the texts of document %s: %w", document, err)
	}
	for index := range chain {
		stored, err := versions.Text(ctx, q, document, chain[index].Number)
		switch {
		case err == nil:
			chain[index].Stored = stored
		case errors.Is(err, versions.ErrCorruptVersion):
			chain[index].Err = err
		default:
			return nil, fmt.Errorf("read version %d of document %s: %w", chain[index].Number, document, err)
		}
	}
	return chain, nil
}

const (
	writeWholeCopyVersions = `
	update public.artifact_versions v set markdown = written.markdown
	  from unnest($1::uuid[], $2::text[]) as written(id, markdown)
	 where v.id = written.id`
	writeDeltaCopyVersions = `
	update public.artifact_version_forms f
	   set delta = written.delta::jsonb, text_sha256 = written.text_sha256, text_length = written.text_length
	  from unnest($1::uuid[], $2::text[], $3::bytea[], $4::integer[]) as written(id, delta, text_sha256, text_length)
	 where f.version_id = written.id`
	writeUnreadCopyDeltas = `
	update public.artifact_version_forms f set delta = written.delta::jsonb
	  from unnest($1::uuid[], $2::text[]) as written(id, delta)
	 where f.version_id = written.id`
)

// writeCopyChain stores each readable version of chain in the form it had, with its new text from texts. insert
// answers for each string of a delta that no read builds a text from, and that version keeps the length and
// SHA-256 it records, which its old text alone matched: it stays unreadable and holds none of its old strings.
func writeCopyChain(ctx context.Context, tx pgx.Tx, document string, chain []copyChainVersion, texts map[int]string, insert func(string) string) error {
	read := make(map[int]copyChainVersion, len(chain))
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
			delta, changed, err := replaceDeltaStrings(version.delta, insert)
			if err != nil {
				return fmt.Errorf("version %d of document %s: %w", version.Number, document, err)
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
			return fmt.Errorf("no new text was given for version %d of document %s, which reads", version.Number, document)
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
			return fmt.Errorf("version %d of document %s is a delta on version %d, which has no new text", version.Number, document, version.Base)
		}
		sum := sha256.Sum256([]byte(text))
		deltaIDs, deltas = append(deltaIDs, version.ID), append(deltas, string(versions.Encode(base, text)))
		sums, lengths = append(sums, sum[:]), append(lengths, len(text))
	}
	if len(wholeIDs) > 0 {
		if _, err := tx.Exec(ctx, writeWholeCopyVersions, wholeIDs, wholes); err != nil {
			return fmt.Errorf("write the whole versions of document %s: %w", document, err)
		}
	}
	if len(deltaIDs) > 0 {
		if _, err := tx.Exec(ctx, writeDeltaCopyVersions, deltaIDs, deltas, sums, lengths); err != nil {
			return fmt.Errorf("write the delta versions of document %s: %w", document, err)
		}
	}
	if len(unreadIDs) > 0 {
		if _, err := tx.Exec(ctx, writeUnreadCopyDeltas, unreadIDs, unread); err != nil {
			return fmt.Errorf("replace the strings of the unread deltas of document %s: %w", document, err)
		}
	}
	if len(wholeIDs)+len(deltaIDs) == 0 {
		return nil
	}
	back, err := versions.Texts(ctx, tx, document, readable)
	if err != nil {
		return fmt.Errorf("%w: document %s: %v", errCopyRewriteUnread, document, err)
	}
	for _, number := range readable {
		if got := back[number]; got.File || got.Text != texts[number] {
			return fmt.Errorf("%w: version %d of document %s reads %d bytes, where %d were written", errCopyRewriteUnread, number, document, len(got.Text), len(texts[number]))
		}
	}
	return nil
}

func replaceDeltaStrings(delta string, insert func(string) string) (string, bool, error) {
	if delta == "" {
		return delta, false, nil
	}
	if ops, ok := decodeVersionDelta(delta); ok {
		mapped, changed, err := mapDeltaStrings(ops, insert)
		if err != nil || !changed {
			return delta, false, err
		}
		out, err := json.Marshal(mapped)
		return string(out), true, err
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

func decodeVersionDelta(delta string) ([]any, bool) {
	var elements []json.RawMessage
	if json.Unmarshal([]byte(delta), &elements) != nil || elements == nil {
		return nil, false
	}
	ops := make([]any, len(elements))
	for i, element := range elements {
		var text string
		if element[0] == '"' && json.Unmarshal(element, &text) == nil {
			ops[i] = text
		} else {
			ops[i] = element
		}
	}
	return ops, true
}

func mapDeltaStrings(ops []any, insert func(string) string) ([]any, bool, error) {
	mapped := slices.Clone(ops)
	changed := false
	for i, op := range ops {
		text, ok := op.(string)
		if !ok {
			continue
		}
		answer := insert(text)
		if !utf8.ValidString(answer) {
			return nil, false, errors.New("an insert was answered with text that is not valid UTF-8")
		}
		mapped[i] = answer
		changed = changed || answer != text
	}
	return mapped, changed, nil
}
