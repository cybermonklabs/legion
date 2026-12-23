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
		panic(fmt.Sprintf("encode version delta: %v", err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

const mapInsertsDocuments = 500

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

const mapInsertsWrite = `
	update public.artifact_version_forms f
	   set delta = mapped.delta::jsonb, text_sha256 = mapped.text_sha256
	  from unnest($1::uuid[], $2::text[], $3::bytea[]) as mapped(version_id, delta, text_sha256)
	 where f.version_id = mapped.version_id`

// Copies address the preceding version by byte offset, so mapped inserts must preserve their
// UTF-8 byte length and the rune boundaries at every copy cut.
func MapInserts(ctx context.Context, tx pgx.Tx, artifactIDs []string, insert func(string) string) error {
	for documents := range slices.Chunk(artifactIDs, mapInsertsDocuments) {
		if err := mapInsertsOf(ctx, tx, documents, insert); err != nil {
			return err
		}
	}
	return nil
}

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
		// A broken chain must retain its digest so reads still refuse its corrupt text.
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
