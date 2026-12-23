package versions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"
)

// Encode computes a reverse byte delta that reconstructs text from base: the delta a version's
// form row holds where its text_form is 2 (artifact_version_forms.delta), base being the text of
// the version numbered one above it.
//
// The result is a JSON array whose elements are either [offset, length] copy ranges (in UTF-8
// bytes of base) or JSON strings of inserted UTF-8 text. Copies are produced from a line diff so
// each copied byte range starts and ends at a line boundary, never mid-rune.
func Encode(base, text string) []byte {
	if text == "" {
		return []byte("[]")
	}
	if base == text {
		return marshalDelta([]any{[2]int{0, len(base)}})
	}

	baseLines := slices.Collect(strings.Lines(base))
	textLines := slices.Collect(strings.Lines(text))

	baseOffsets := make([]int, len(baseLines)+1)
	for i, line := range baseLines {
		baseOffsets[i+1] = baseOffsets[i] + len(line)
	}

	matcher := difflib.NewMatcher(baseLines, textLines)
	var ops []any
	var pendingInsert strings.Builder
	flushInsert := func() {
		if pendingInsert.Len() > 0 {
			ops = append(ops, pendingInsert.String())
			pendingInsert.Reset()
		}
	}

	for _, op := range matcher.GetOpCodes() {
		switch op.Tag {
		case 'e':
			off := baseOffsets[op.I1]
			length := baseOffsets[op.I2] - off
			if length == 0 {
				continue
			}
			flushInsert()
			if len(ops) > 0 {
				if prev, ok := ops[len(ops)-1].([2]int); ok && prev[0]+prev[1] == off {
					ops[len(ops)-1] = [2]int{prev[0], prev[1] + length}
					continue
				}
			}
			ops = append(ops, [2]int{off, length})
		case 'i', 'r':
			for _, line := range textLines[op.J1:op.J2] {
				pendingInsert.WriteString(line)
			}
		case 'd':
			// Deleted lines emit nothing.
		}
	}
	flushInsert()
	if len(ops) == 0 {
		return []byte("[]")
	}
	return marshalDelta(ops)
}

func marshalDelta(ops []any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ops); err != nil {
		// ops holds only copies, each a [2]int or the JSON a stored delta holds it as, and strings,
		// which never fail JSON encoding.
		panic(fmt.Sprintf("encode version delta: %v", err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// mapInsertsDocuments is how many documents one read of MapInserts takes: it holds the rewritten
// deltas of those documents until it writes them.
const mapInsertsDocuments = 500

// mapInsertsRead reads, of the documents $1, each delta row and each row directly above one, the
// row its delta applies to, newest first in each document.
const mapInsertsRead = `
	select v.artifact_id::text, v.number, v.id::text, v.markdown, f.text_form, f.delta_base, f.delta::text, f.text_length, f.text_sha256
	  from artifact_versions v
	  left join public.artifact_version_forms f on f.version_id = v.id
	 where v.artifact_id = any($1::uuid[])
	   and (v.markdown is null and f.text_form = 2
	        or exists (select 1
	                     from artifact_versions below
	                     join public.artifact_version_forms below_form on below_form.version_id = below.id
	                    where below.artifact_id = v.artifact_id and below.number = v.number - 1
	                      and below.markdown is null and below_form.text_form = 2))
	 order by v.artifact_id, v.number desc`

// mapInsertsWrite records, in the form row of each version $1, its delta $2 and the SHA-256 $3 of
// its text.
const mapInsertsWrite = `
	update public.artifact_version_forms f
	   set delta = mapped.delta::jsonb, text_sha256 = mapped.text_sha256
	  from unnest($1::uuid[], $2::text[], $3::bytea[]) as mapped(version_id, delta, text_sha256)
	 where f.version_id = mapped.version_id`

// MapInserts rewrites, in tx, the delta of each delta version of the documents artifactIDs: each
// string the delta inserts becomes insert of that string, while its copies, and the order of its
// copies and inserts, stay. Down each chain from its whole version, it builds each version's text
// from the version above it as that stands in tx, and records anew each version whose delta it
// rewrote or whose text so built has another SHA-256 than its form row records. So a read of the
// version (TextOf, Text) builds the mapped text, and its recorded length and SHA-256 agree with
// it, also where the caller replaced the text of a whole version above it in tx before.
//
// insert must answer valid UTF-8 of its argument's byte length: a copy of the version below
// addresses this version's text by byte offset, so the text keeps the length its form row records.
// Each text the mapped inserts build must also stay valid UTF-8 where a copy below cuts it, as it
// does where insert keeps each '\n' where it stands, since Encode cuts copies at lines. Otherwise
// MapInserts answers an error naming the document and the version, and tx holds the writes of the
// documents read before it, so the caller rolls tx back.
//
// A delta whose chain to a whole version is broken, or that builds no valid UTF-8 text of its
// recorded length from the version above it before its inserts are mapped, has its inserts mapped
// and keeps the SHA-256 it records, so a read refuses it as corrupt, and each version below it. A
// delta that is no JSON array stays as it is.
func MapInserts(ctx context.Context, tx pgx.Tx, artifactIDs []string, insert func(string) string) error {
	for documents := range slices.Chunk(artifactIDs, mapInsertsDocuments) {
		if err := mapInsertsOf(ctx, tx, documents, insert); err != nil {
			return err
		}
	}
	return nil
}

// chainText is the text a version builds down its chain from a whole version, before the
// caller's inserts and with them.
type chainText struct {
	before, after string
}

func mapInsertsOf(ctx context.Context, tx pgx.Tx, artifactIDs []string, insert func(string) string) error {
	rows, err := tx.Query(ctx, mapInsertsRead, artifactIDs)
	if err != nil {
		return fmt.Errorf("read the delta versions of the documents: %w", err)
	}
	defer rows.Close()
	var ids, deltas []string
	var sums [][]byte
	var artifact string
	var above int
	// base is the text of the version numbered one above the current row, nil where the chain to
	// a whole version is broken there.
	var base *chainText
	for rows.Next() {
		var (
			doc, id           string
			number            int
			markdown, delta   *string
			form              *int16
			deltaBase, length *int
			sum               []byte
		)
		if err := rows.Scan(&doc, &number, &id, &markdown, &form, &deltaBase, &delta, &length, &sum); err != nil {
			return fmt.Errorf("read a delta version: %w", err)
		}
		if doc != artifact || number != above-1 {
			base = nil
		}
		artifact, above = doc, number
		if markdown != nil {
			base = &chainText{before: *markdown, after: *markdown}
			continue
		}
		if form == nil || *form != 2 {
			base = nil
			continue
		}
		// The form row's shape check holds a delta, its base, a SHA-256 and a length on every row
		// of text_form 2.
		before, ok := decodeDelta(*delta)
		if !ok {
			base = nil
			continue
		}
		after, changed, err := mapDeltaInserts(before, insert)
		if err != nil {
			return fmt.Errorf("version %d of document %s: %w", number, doc, err)
		}
		var built *chainText
		if base != nil && *deltaBase == number+1 {
			if text, ok := buildDelta(base.before, before, *length); ok {
				mapped, ok := buildDelta(base.after, after, *length)
				if !ok {
					return fmt.Errorf("version %d of document %s builds text that is not valid UTF-8 once its inserts and those of the versions above it are mapped", number, doc)
				}
				built = &chainText{before: text, after: mapped}
			}
		}
		base = built
		recorded := sum
		if built != nil {
			mappedSum := sha256.Sum256([]byte(built.after))
			recorded = mappedSum[:]
		}
		if !changed && bytes.Equal(recorded, sum) {
			continue
		}
		encoded := *delta
		if changed {
			encoded = string(marshalDelta(after))
		}
		ids, deltas, sums = append(ids, id), append(deltas, encoded), append(sums, recorded)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the delta versions of the documents: %w", err)
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, mapInsertsWrite, ids, deltas, sums); err != nil {
		return fmt.Errorf("record the rewritten delta versions: %w", err)
	}
	return nil
}

// decodeDelta is the elements of a stored delta, each insert as its string and each other element
// as its JSON, and false for a delta that is no JSON array.
func decodeDelta(delta string) ([]any, bool) {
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

// mapDeltaInserts is ops with each insert mapped through insert, and whether any insert changed. It
// refuses an insert answered at another byte length or as text that is not valid UTF-8.
func mapDeltaInserts(ops []any, insert func(string) string) ([]any, bool, error) {
	mapped := slices.Clone(ops)
	changed := false
	for i, op := range ops {
		text, ok := op.(string)
		if !ok {
			continue
		}
		answer := insert(text)
		if len(answer) != len(text) {
			return nil, false, fmt.Errorf("an insert of %d bytes was answered with %d", len(text), len(answer))
		}
		if !utf8.ValidString(answer) {
			return nil, false, fmt.Errorf("an insert was answered with text that is not valid UTF-8")
		}
		mapped[i] = answer
		changed = changed || answer != text
	}
	return mapped, changed, nil
}

// buildDelta is the text ops build from base, as artifact_version_text builds it, and false where
// they build none: a copy outside base, an element that is neither an insert nor a copy, a text of
// another byte length than length, or one that is not valid UTF-8. A copy's offset and length are
// JSON numbers of integral value, as the SQL function reads them.
func buildDelta(base string, ops []any, length int) (string, bool) {
	var text strings.Builder
	text.Grow(length)
	for _, op := range ops {
		switch op := op.(type) {
		case string:
			text.WriteString(op)
		case json.RawMessage:
			var span []float64
			if json.Unmarshal(op, &span) != nil || len(span) != 2 {
				return "", false
			}
			offset, n := span[0], span[1]
			if offset != math.Trunc(offset) || n != math.Trunc(n) || offset < 0 || n < 0 ||
				offset > float64(len(base)) || n > float64(len(base))-offset {
				return "", false
			}
			text.WriteString(base[int(offset) : int(offset)+int(n)])
		}
		if text.Len() > length {
			return "", false
		}
	}
	if text.Len() != length || !utf8.ValidString(text.String()) {
		return "", false
	}
	return text.String(), true
}
