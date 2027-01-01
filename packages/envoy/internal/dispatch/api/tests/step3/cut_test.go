//go:build testhooks

package step3_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/blake2b"
)

const step3Tail = 16383

var step3Cuts = []struct{ cut, aim int }{{500, 30}, {2000, 120}}

type step3Word struct {
	lexeme string
	at     []uint16
}

type step3Held struct {
	lexeme string
	weight uint16
}

type step3Place struct {
	at   uint16
	held []step3Held
}

func step3Parse(raw []byte) ([]step3Word, error) {
	if len(raw) < 4 {
		return nil, errors.New("a vector of fewer than four bytes")
	}
	words, at := make([]step3Word, 0, binary.BigEndian.Uint32(raw)), 4
	for range binary.BigEndian.Uint32(raw) {
		end := bytes.IndexByte(raw[at:], 0)
		if end < 0 {
			return nil, errors.New("a word without its end")
		}
		word := step3Word{lexeme: string(raw[at : at+end])}
		at += end + 1
		word.at = make([]uint16, binary.BigEndian.Uint16(raw[at:]))
		at += 2
		for i := range word.at {
			word.at[i] = binary.BigEndian.Uint16(raw[at:])
			at += 2
		}
		words = append(words, word)
	}
	return words, nil
}

func step3Places(words []step3Word) (places []step3Place, whole bool) {
	by, whole := map[uint16][]step3Held{}, true
	for _, word := range words {
		whole = whole && len(word.at) > 0
		for _, at := range word.at {
			by[at&0x3FFF] = append(by[at&0x3FFF], step3Held{word.lexeme, at & 0xC000})
		}
	}
	for at, held := range by {
		places = append(places, step3Place{at, held})
	}
	slices.SortFunc(places, func(a, b step3Place) int { return int(a.at) - int(b.at) })
	return places, whole
}

type step3Marks map[string]uint64

func (m step3Marks) of(lexeme string) uint64 {
	mark, known := m[lexeme]
	if !known {
		hash, _ := blake2b.New(8, nil)
		_, _ = io.WriteString(hash, lexeme)
		mark = binary.BigEndian.Uint64(hash.Sum(nil))
		if len(m) > 2_000_000 {
			clear(m)
		}
		m[lexeme] = mark
	}
	return mark
}

func step3Pieces(places []step3Place, aim int, marks step3Marks, piece func([]step3Place)) {
	least, most, odds := aim/4, aim*4, uint64(aim-aim/4)
	start, size, before := 0, 0, uint64(0)
	for i, place := range places {
		if place.at == step3Tail {
			if i > start {
				piece(places[start:i])
			}
			part := []step3Held{}
			for _, one := range place.held {
				if len(part) >= least && (marks.of(one.lexeme)%odds == 0 || len(part) >= most) {
					piece([]step3Place{{step3Tail, part}})
					part = []step3Held{}
				}
				part = append(part, one)
			}
			if len(part) > 0 {
				piece([]step3Place{{step3Tail, part}})
			}
			return
		}
		mark := marks.of(place.held[0].lexeme)
		if size >= least && ((mark^(before*31))%odds == 0 || size >= most) {
			piece(places[start:i])
			start, size = i, 0
		}
		size += len(place.held)
		before = mark
	}
	if start < len(places) {
		piece(places[start:])
	}
}

func step3Body(part []step3Place) (start, span int, body []byte) {
	first := part[0].at
	words := map[string][]uint16{}
	for _, place := range part {
		for _, one := range place.held {
			words[one.lexeme] = append(words[one.lexeme], one.weight|(place.at-first+1))
		}
	}
	order := make([]string, 0, len(words))
	for lexeme := range words {
		order = append(order, lexeme)
	}
	slices.SortFunc(order, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	body = binary.BigEndian.AppendUint32(nil, uint32(len(order)))
	for _, lexeme := range order {
		body = append(append(body, lexeme...), 0)
		body = binary.BigEndian.AppendUint16(body, uint16(len(words[lexeme])))
		for _, at := range words[lexeme] {
			body = binary.BigEndian.AppendUint16(body, at)
		}
	}
	return int(first) - 1, int(part[len(part)-1].at-first) + 1, body
}

const step3Head = "PGCOPY\n\xff\r\n\x00\x00\x00\x00\x00\x00\x00\x00\x00"

type step3Table struct {
	name string
	rows []byte
}

func (t *step3Table) add(fields ...[]byte) {
	if len(t.rows) == 0 {
		t.rows = append(t.rows, step3Head...)
	}
	t.rows = binary.BigEndian.AppendUint16(t.rows, uint16(len(fields)))
	for _, field := range fields {
		t.rows = append(binary.BigEndian.AppendUint32(t.rows, uint32(len(field))), field...)
	}
}

func (t *step3Table) flush(ctx context.Context, conn *pgxpool.Conn, least int) error {
	if len(t.rows) <= least {
		return nil
	}
	rows := binary.BigEndian.AppendUint16(t.rows, 0xFFFF)
	t.rows = t.rows[:0]
	_, err := conn.Conn().PgConn().CopyFrom(ctx, bytes.NewReader(rows), "copy drawn."+t.name+" from stdin (format binary)")
	return err
}

func step3Int(value int) []byte   { return binary.BigEndian.AppendUint32(nil, uint32(value)) }
func step3Small(value int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(value)) }

func step3Array(oid, width int, values []int) []byte {
	if len(values) == 0 {
		return slices.Concat(step3Int(0), step3Int(0), step3Int(oid))
	}
	out := slices.Concat(step3Int(1), step3Int(0), step3Int(oid), step3Int(len(values)), step3Int(1))
	for _, value := range values {
		out = append(out, step3Int(width)...)
		switch width {
		case 2:
			out = append(out, step3Small(value)...)
		case 8:
			out = binary.BigEndian.AppendUint64(out, uint64(value))
		default:
			out = append(out, step3Int(value)...)
		}
	}
	return out
}

type step3Count struct{ documents, versions, kept, pieces, listed, words int }

type step3Cutter struct {
	marks  step3Marks
	pieces []*step3Table
	lists  []*step3Table
	placed []*step3Table
	words  *step3Table
	count  step3Count
}

func newStep3Cutter() *step3Cutter {
	c := &step3Cutter{marks: step3Marks{}, words: &step3Table{name: "words (lexeme, artifact_id, first, last, written)"}}
	for _, form := range step3Cuts {
		c.pieces = append(c.pieces, &step3Table{name: fmt.Sprintf("piece_%d (artifact_id, piece, span, body, written)", form.cut)})
		c.lists = append(c.lists, &step3Table{name: fmt.Sprintf("list_%d (artifact_id, number, pieces, starts, written)", form.cut)})
		c.placed = append(c.placed, &step3Table{name: fmt.Sprintf("placed_%d (lexeme, artifact_id, first, last, at, written)", form.cut)})
	}
	return c
}

func (c *step3Cutter) flush(ctx context.Context, conn *pgxpool.Conn, least int) error {
	for _, table := range append(slices.Concat(c.pieces, c.lists, c.placed), c.words) {
		if err := table.flush(ctx, conn, least); err != nil {
			return fmt.Errorf("write %s: %w", table.name, err)
		}
	}
	return nil
}

type step3Span struct {
	first, last  int
	began, ended []byte
}

type step3Known struct {
	piece, start int
}

func (c *step3Cutter) document(ctx context.Context, conn *pgxpool.Conn, id []byte, cut bool, next func() (number int, raw, written []byte, err error)) error {
	held, made := make([]map[[16]byte]int, len(step3Cuts)), make([]int, len(step3Cuts))
	spans, lists := map[string]*step3Span{}, make([][]step3Known, len(step3Cuts))
	places, added := make([]map[string][]int, len(step3Cuts)), make([]map[string][]byte, len(step3Cuts))
	for i := range places {
		places[i], added[i] = map[string][]int{}, map[string][]byte{}
	}
	newest := 0
	var last []byte
	var words []step3Word
	comes := false
	c.count.documents++
	for {
		number, raw, written, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		c.count.versions++
		if raw == nil {
			continue
		}
		newest = number
		if last == nil || !bytes.Equal(raw, last) {
			if words, err = step3Parse(raw); err != nil {
				return err
			}
			last = raw
			if cut {
				var stand []step3Place
				if stand, comes = step3Places(words); comes {
					for i, form := range step3Cuts {
						here := map[[16]byte]int{}
						lists[i] = nil
						step3Pieces(stand, form.aim, c.marks, func(part []step3Place) {
							start, span, body := step3Body(part)
							var key [16]byte
							hash, _ := blake2b.New(16, nil)
							_, _ = hash.Write(body)
							copy(key[:], hash.Sum(nil))
							piece, known := here[key]
							if !known {
								piece, known = held[i][key]
							}
							if !known {
								made[i]++
								piece = made[i]
								c.pieces[i].add(id, step3Int(piece), step3Small(span), body, written)
								for _, place := range part {
									for _, one := range place.held {
										places[i][one.lexeme] = append(places[i][one.lexeme], piece<<16|int(one.weight|(place.at-part[0].at+1)))
										added[i][one.lexeme] = written
									}
								}
								c.count.pieces++
							}
							here[key] = piece
							lists[i] = append(lists[i], step3Known{piece, start})
						})
						held[i] = here
					}
				}
			}
		}
		for _, word := range words {
			if span := spans[word.lexeme]; span != nil {
				span.last, span.ended = number, written
			} else {
				spans[word.lexeme] = &step3Span{number, number, written, written}
			}
		}
		switch {
		case cut && comes:
			for i, list := range lists {
				pieces, starts := make([]int, len(list)), make([]int, len(list))
				for at, one := range list {
					pieces[at], starts[at] = one.piece, one.start
				}
				c.lists[i].add(id, step3Int(number), step3Array(pgtypeInt4, 4, pieces), step3Array(pgtypeInt2, 2, starts), written)
				c.count.listed += len(list)
			}
		case cut:
			c.count.kept++
		}
		if err := c.flush(ctx, conn, 8<<20); err != nil {
			return err
		}
	}
	for lexeme, span := range spans {
		stays := span.last == newest
		written := span.ended
		if stays {
			written = span.began
		}
		c.words.add([]byte(lexeme), id, step3Int(span.first), step3Int(span.last), written)
		if cut {
			for i, held := range places {
				if at := held[lexeme]; len(at) > 0 {
					if stays {
						written = added[i][lexeme]
					}
					c.placed[i].add([]byte(lexeme), id, step3Int(span.first), step3Int(span.last), step3Array(pgtypeInt8, 8, at), written)
				}
			}
		}
	}
	c.count.words += len(spans)
	return c.flush(ctx, conn, 8<<20)
}

const (
	pgtypeInt8 = 20
	pgtypeInt4 = 23
	pgtypeInt2 = 21
)

func step3Rows(in *bufio.Reader, row func(number int, raw, written []byte) error) error {
	head := make([]byte, 19)
	if _, err := io.ReadFull(in, head); err != nil {
		return err
	}
	for {
		var fields int16
		if err := binary.Read(in, binary.BigEndian, &fields); err != nil || fields == -1 {
			return err
		}
		values := make([][]byte, fields)
		for i := range values {
			var size int32
			if err := binary.Read(in, binary.BigEndian, &size); err != nil {
				return err
			}
			if size < 0 {
				continue
			}
			values[i] = make([]byte, size)
			if _, err := io.ReadFull(in, values[i]); err != nil {
				return err
			}
		}
		if err := row(int(binary.BigEndian.Uint32(values[0])), values[1], values[2]); err != nil {
			return err
		}
	}
}

type step3Document struct {
	id       string
	raw      [16]byte
	versions int
}

// step3Build cuts every old version of each document of more than rowsFrom versions.
func step3Build(ctx context.Context, pool *pgxpool.Pool, workers, piecesFrom, rowsFrom int) (total step3Count, err error) {
	rows, err := pool.Query(ctx, `select artifact_id::text, artifact_id, max(number) from public.artifact_versions group by 1, 2 having max(number) > $1
		order by sum(pg_column_size(search)) desc nulls last`, rowsFrom)
	if err != nil {
		return total, err
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d step3Document, err error) {
		err = row.Scan(&d.id, &d.raw, &d.versions)
		return d, err
	})
	if err != nil {
		return total, err
	}
	work := make(chan step3Document)
	var group sync.WaitGroup
	var mu sync.Mutex
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	for range workers {
		group.Go(func() {
			cutter := newStep3Cutter()
			if err := step3Worker(ctx, pool, cutter, work, piecesFrom); err != nil {
				stop(err)
			}
			mu.Lock()
			defer mu.Unlock()
			for to, from := range map[*int]int{&total.documents: cutter.count.documents, &total.versions: cutter.count.versions, &total.kept: cutter.count.kept,
				&total.pieces: cutter.count.pieces, &total.listed: cutter.count.listed, &total.words: cutter.count.words} {
				*to += from
			}
		})
	}
feed:
	for _, document := range documents {
		select {
		case work <- document:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	group.Wait()
	return total, context.Cause(ctx)
}

func step3Worker(ctx context.Context, pool *pgxpool.Pool, cutter *step3Cutter, work <-chan step3Document, piecesFrom int) error {
	read, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer read.Release()
	write, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer write.Release()
	for document := range work {
		if err := step3CutOne(ctx, read, write, cutter, document, piecesFrom); err != nil {
			return fmt.Errorf("document %s: %w", document.id, err)
		}
	}
	return cutter.flush(ctx, write, 0)
}

func step3CutOne(ctx context.Context, read, write *pgxpool.Conn, cutter *step3Cutter, document step3Document, piecesFrom int) error {
	type version struct {
		number       int
		raw, written []byte
	}
	out, in := io.Pipe()
	versions, failed := make(chan version, 2), make(chan error, 2)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_, err := read.Conn().PgConn().CopyTo(ctx, in, fmt.Sprintf(`copy (select number, search, created_at from public.artifact_versions
			where artifact_id = '%s' and number < %d order by number) to stdout (format binary)`, document.id, document.versions))
		_ = in.CloseWithError(err)
	}()
	go func() {
		defer close(versions)
		err := step3Rows(bufio.NewReaderSize(out, 1<<20), func(number int, raw, written []byte) error {
			select {
			case versions <- version{number, raw, written}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err == nil {
			_, err = io.Copy(io.Discard, out)
		}
		_ = out.CloseWithError(err)
		failed <- err
	}()
	return cutter.document(ctx, write, document.raw[:], document.versions > piecesFrom, func() (int, []byte, []byte, error) {
		one, more := <-versions
		if more {
			return one.number, one.raw, one.written, nil
		}
		if err := <-failed; err != nil {
			return 0, nil, nil, err
		}
		return 0, nil, nil, io.EOF
	})
}
