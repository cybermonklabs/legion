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
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/blake2b"
)

const step3Tail = 16383

// step3Aims is how many places a piece of each cut aims at.
var step3Aims = map[int]int{500: 30, 2000: 120}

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

func (t *step3Table) flush(ctx context.Context, conn *pgx.Conn, least int) error {
	if len(t.rows) <= least {
		return nil
	}
	rows := binary.BigEndian.AppendUint16(t.rows, 0xFFFF)
	t.rows = t.rows[:0]
	_, err := conn.PgConn().CopyFrom(ctx, bytes.NewReader(rows), "copy "+t.name+" from stdin (format binary)")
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
		default:
			out = append(out, step3Int(value)...)
		}
	}
	return out
}

func step3Texts(values []string) []byte {
	out := slices.Concat(step3Int(1), step3Int(0), step3Int(pgtypeText), step3Int(len(values)), step3Int(1))
	for _, value := range values {
		out = append(append(out, step3Int(len(value))...), value...)
	}
	return out
}

type step3Count struct{ documents, versions, uncut, pieces, listed, sections, packed, words int }

// step3Plan is what the cutter writes: P's pieces, lists and word rows of whole histories for some cuts, and the folded
// form's sections for some cuts, of documents with over old versions or more, into the tables whose names begin with into.
type step3Plan struct {
	pieces, folded []int
	fold, over     int
	into           string
}

// step3PiecesFrom and step3RowsFrom are the version counts above which P keeps pieces and word rows.
const step3PiecesFrom, step3RowsFrom = 20, 3

// foldedTo is the last version of a document, by its newest one, that stands in a section.
func (p step3Plan) foldedTo(newest int) int {
	if len(p.folded) == 0 || newest <= p.over {
		return 0
	}
	return (newest - 1) / p.fold * p.fold
}

type step3Piece struct {
	key   [16]byte
	start int
	span  int
	body  []byte
	part  []step3Place
}

// step3Known numbers the pieces of versions that share them: a whole history for P, and one section for the folded form.
type step3Known struct {
	held map[[16]byte]int
	made int
}

func (k *step3Known) number(pieces []step3Piece, fresh func(number int, piece step3Piece)) (numbers, starts []int) {
	here := make(map[[16]byte]int, len(pieces))
	for _, piece := range pieces {
		number, known := here[piece.key]
		if !known {
			number, known = k.held[piece.key]
		}
		if !known {
			k.made++
			number = k.made
			fresh(number, piece)
		}
		here[piece.key] = number
		numbers, starts = append(numbers, number), append(starts, piece.start)
	}
	k.held = here
	return numbers, starts
}

type step3Spans map[string]*[2]int

func (s step3Spans) add(words []step3Word, number int) {
	for _, word := range words {
		if span := s[word.lexeme]; span != nil {
			span[1] = number
		} else {
			s[word.lexeme] = &[2]int{number, number}
		}
	}
}

// step3Section is one fold: the versions from first on, with each word's first and last version and its places in each cut's pieces.
type step3Section struct {
	first  int
	spans  step3Spans
	known  []step3Known
	places []map[string][]int
}

func newStep3Section(first, cuts int) *step3Section {
	s := &step3Section{first: first, spans: step3Spans{}, known: make([]step3Known, cuts), places: make([]map[string][]int, cuts)}
	for i := range s.places {
		s.places[i] = map[string][]int{}
	}
	return s
}

type step3Cutter struct {
	plan     step3Plan
	marks    step3Marks
	pieces   []*step3Table
	lists    []*step3Table
	words    *step3Table
	sections []*step3Table
	listed   []*step3Table
	count    step3Count
}

func newStep3Cutter(plan step3Plan) *step3Cutter {
	c := &step3Cutter{plan: plan, marks: step3Marks{}, words: &step3Table{name: plan.into + "words (lexeme, artifact_id, first, last)"}}
	for _, cut := range plan.pieces {
		c.pieces = append(c.pieces, &step3Table{name: fmt.Sprintf("%spiece_%d (artifact_id, piece, span, body)", plan.into, cut)})
		c.lists = append(c.lists, &step3Table{name: fmt.Sprintf("%slist_%d (artifact_id, number, pieces, starts)", plan.into, cut)})
	}
	for _, cut := range plan.folded {
		c.sections = append(c.sections, &step3Table{name: fmt.Sprintf("%spack_%d (artifact_id, section, word, words, spans, starts, at)", plan.into, cut)})
		c.listed = append(c.listed, &step3Table{name: fmt.Sprintf("%slists_%d (artifact_id, number, pieces, starts)", plan.into, cut)})
	}
	return c
}

func (c *step3Cutter) flush(ctx context.Context, conn *pgx.Conn, least int) error {
	for _, table := range append(slices.Concat(c.pieces, c.lists, c.sections, c.listed), c.words) {
		if err := table.flush(ctx, conn, least); err != nil {
			return step3Where{"write " + table.name, err}
		}
	}
	return nil
}

func (c *step3Cutter) cut(words []step3Word) map[int][]step3Piece {
	places, whole := step3Places(words)
	if !whole {
		return nil
	}
	cuts := map[int][]step3Piece{}
	for _, cut := range slices.Concat(c.plan.pieces, c.plan.folded) {
		if _, is := cuts[cut]; is {
			continue
		}
		pieces := []step3Piece{}
		step3Pieces(places, step3Aims[cut], c.marks, func(part []step3Place) {
			piece := step3Piece{part: part}
			piece.start, piece.span, piece.body = step3Body(part)
			hash, _ := blake2b.New(16, nil)
			_, _ = hash.Write(piece.body)
			copy(piece.key[:], hash.Sum(nil))
			pieces = append(pieces, piece)
		})
		cuts[cut] = pieces
	}
	return cuts
}

// step3PackAim is how many bytes of words and places a packed row aims at: four such rows fill a page, and none is stored aside.
const step3PackAim = 1800

// close writes a section, with its words in order and many of them in one row: each word's first and last version stand
// together in a span, and starts says where its places begin.
func (c *step3Cutter) close(id []byte, section *step3Section) error {
	if section == nil {
		return nil
	}
	c.count.sections++
	lexemes := slices.Sorted(maps.Keys(section.spans))
	for i, table := range c.sections {
		var words []string
		var spans, starts, at []int
		size := 0
		for turn, lexeme := range lexemes {
			span, places := section.spans[lexeme], section.places[i][lexeme]
			words, spans, starts, at = append(words, lexeme), append(spans, (span[0]-section.first)<<7|(span[1]-section.first)), append(starts, len(at)), append(at, places...)
			if size += len(lexeme) + 8 + 4*len(places); size >= step3PackAim || turn == len(lexemes)-1 {
				table.add(id, step3Int(section.first), []byte(words[0]), step3Texts(words), step3Array(pgtypeInt2, 2, spans), step3Array(pgtypeInt2, 2, starts), step3Array(pgtypeInt4, 4, at))
				c.count.packed++
				words, spans, starts, at, size = nil, nil, nil, nil, 0
			}
		}
	}
	for i := range section.known {
		if section.known[i].made > math.MaxInt16 {
			return step3Where{fmt.Sprintf("a section with %d pieces", section.known[i].made), errors.ErrUnsupported}
		}
	}
	return nil
}

// document reads versions in the order of their numbers, and writes the plan's rows of them.
func (c *step3Cutter) document(ctx context.Context, conn *pgx.Conn, id []byte, newest int, next func() (number int, raw []byte, err error)) error {
	spans, known := step3Spans{}, make([]step3Known, len(c.plan.pieces))
	var section *step3Section
	var last []byte
	var words []step3Word
	var cuts map[int][]step3Piece
	folded, whole := c.plan.foldedTo(newest), len(c.plan.pieces) > 0 && newest > step3PiecesFrom
	c.count.documents++
	for {
		number, raw, err := next()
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
		if last == nil || !bytes.Equal(raw, last) {
			if words, err = step3Parse(raw); err != nil {
				return err
			}
			last, cuts = raw, nil
			if whole || number <= folded {
				cuts = c.cut(words)
			}
		}
		if (whole || number <= folded) && cuts == nil {
			c.count.uncut++
		}
		if number <= folded {
			if first := (number-1)/c.plan.fold*c.plan.fold + 1; section == nil || section.first != first {
				if err := c.close(id, section); err != nil {
					return err
				}
				section = newStep3Section(first, len(c.plan.folded))
			}
			section.spans.add(words, number)
			for i, cut := range c.plan.folded {
				if cuts == nil {
					continue
				}
				numbers, starts := section.known[i].number(cuts[cut], func(number int, piece step3Piece) {
					c.count.pieces++
					for _, place := range piece.part {
						for _, one := range place.held {
							section.places[i][one.lexeme] = append(section.places[i][one.lexeme], number<<16|int(one.weight|(place.at-piece.part[0].at+1)))
						}
					}
				})
				c.listed[i].add(id, step3Int(number), step3Array(pgtypeInt2, 2, numbers), step3Array(pgtypeInt2, 2, starts))
				c.count.listed += len(numbers)
			}
		}
		if len(c.plan.pieces) > 0 && newest > step3RowsFrom {
			spans.add(words, number)
			for i, cut := range c.plan.pieces {
				if !whole || cuts == nil {
					continue
				}
				numbers, starts := known[i].number(cuts[cut], func(number int, piece step3Piece) {
					c.count.pieces++
					c.pieces[i].add(id, step3Int(number), step3Small(piece.span), piece.body)
				})
				c.lists[i].add(id, step3Int(number), step3Array(pgtypeInt4, 4, numbers), step3Array(pgtypeInt2, 2, starts))
				c.count.listed += len(numbers)
			}
		}
		if err := c.flush(ctx, conn, 8<<20); err != nil {
			return err
		}
	}
	if err := c.close(id, section); err != nil {
		return err
	}
	for lexeme, span := range spans {
		c.words.add([]byte(lexeme), id, step3Int(span[0]), step3Int(span[1]))
	}
	c.count.words += len(spans)
	return c.flush(ctx, conn, 8<<20)
}

const (
	pgtypeInt4 = 23
	pgtypeText = 25
	pgtypeInt2 = 21
)

func step3Rows(in *bufio.Reader, row func(number int, raw []byte) error) error {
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
		if err := row(int(binary.BigEndian.Uint32(values[0])), values[1]); err != nil {
			return err
		}
	}
}

type step3Document struct {
	id     string
	raw    [16]byte
	newest int
}

// step3Build writes the plan's rows of every document that has any, by several workers.
func step3Build(ctx context.Context, pool *pgxpool.Pool, workers int, plan step3Plan) (total step3Count, err error) {
	least := plan.fold
	if len(plan.pieces) > 0 {
		least = step3RowsFrom
	}
	rows, err := pool.Query(ctx, `select artifact_id::text, artifact_id, max(number) from public.artifact_versions group by 1, 2 having max(number) > $1
		order by sum(pg_column_size(search)) desc nulls last`, least)
	if err != nil {
		return total, err
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d step3Document, err error) {
		err = row.Scan(&d.id, &d.raw, &d.newest)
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
			cutter := newStep3Cutter(plan)
			if err := step3Worker(ctx, pool, cutter, work); err != nil {
				stop(err)
			}
			mu.Lock()
			defer mu.Unlock()
			for to, from := range map[*int]int{&total.documents: cutter.count.documents, &total.versions: cutter.count.versions, &total.uncut: cutter.count.uncut,
				&total.pieces: cutter.count.pieces, &total.listed: cutter.count.listed, &total.sections: cutter.count.sections, &total.packed: cutter.count.packed, &total.words: cutter.count.words} {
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

func step3Worker(ctx context.Context, pool *pgxpool.Pool, cutter *step3Cutter, work <-chan step3Document) error {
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
		last := document.newest - 1
		if len(cutter.plan.pieces) == 0 {
			last = cutter.plan.foldedTo(document.newest)
		}
		if err := step3CutOne(ctx, read.Conn(), write.Conn(), cutter, document, fmt.Sprintf(`select number, search from public.artifact_versions
			where artifact_id = '%s' and number <= %d order by number`, document.id, last)); err != nil {
			return step3Where{"document " + document.id, err}
		}
	}
	return cutter.flush(ctx, write.Conn(), 0)
}

func step3CutOne(ctx context.Context, read, write *pgx.Conn, cutter *step3Cutter, document step3Document, query string) error {
	type version struct {
		number int
		raw    []byte
	}
	out, in := io.Pipe()
	versions, failed := make(chan version, 2), make(chan error, 2)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_, err := read.PgConn().CopyTo(ctx, in, "copy ("+query+") to stdout (format binary)")
		_ = in.CloseWithError(err)
	}()
	go func() {
		defer close(versions)
		err := step3Rows(bufio.NewReaderSize(out, 1<<20), func(number int, raw []byte) error {
			select {
			case versions <- version{number, raw}:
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
	return cutter.document(ctx, write, document.raw[:], document.newest, func() (int, []byte, error) {
		one, more := <-versions
		if more {
			return one.number, one.raw, nil
		}
		if err := <-failed; err != nil {
			return 0, nil, err
		}
		return 0, nil, io.EOF
	})
}
