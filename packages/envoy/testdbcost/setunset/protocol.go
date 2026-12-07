package setunset

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"slices"
	"strconv"
	"strings"
)

// session follows the messages one client connection sends after its startup message and records,
// in their order, the work each asks of the server:
//
//   - a Query ('Q'): "query: " and its SQL text;
//   - a Parse ('P'): "parse", the parameter types it names, if any, and its SQL text;
//   - an Execute ('E'): "execute", the values its portal was bound with (bindingOf), its row limit
//     where it has one, and the SQL text of the statement the portal binds, so that a statement
//     prepared once and run again is recorded at each run, with the values of that run;
//   - a Bind ('B') whose portal the client never executes, recorded when the portal ends (another
//     Bind to its name, a Close, a Query for the unnamed portal, the connection's end), or at once
//     where it binds a named portal that exists, which the server refuses, as "bind, never
//     executed" with the same text an Execute would have;
//   - a FunctionCall ('F'): "call function", the function's OID and its arguments;
//   - the COPY data the client sends ('d'), as one record at the CopyDone ('c') or CopyFail ('f')
//     that ends it: its length and SHA-256, whatever messages it came in.
//
// It keeps the client's prepared statements and portals by name, as the server does: a Parse or
// Bind to the unnamed one replaces it, one to a named one that exists is refused and leaves it, a
// Close ends one, a Close of a statement also ends the portals bound to it, and a Query ends the
// unnamed statement and the unnamed portal. A message it cannot read is recorded as malformed,
// with its length and SHA-256. A Describe, Sync, Flush or Terminate asks for no work of its own and
// is not recorded; neither is an authentication message, which can carry a password.
type session struct {
	c          *connection
	statements map[string]*statement
	portals    map[string]*portal
	copying    bool
	copied     int
	digest     hash.Hash
}

// statement is a statement the client prepared (Parse).
type statement struct{ sql string }

// portal is a portal the client bound (Bind): the statement it binds, or, where the client had no
// statement of that name, the name; the text bindingOf gave its values; and whether the client has
// executed it.
type portal struct {
	statement *statement
	name      string
	binding   string
	executed  bool
}

func newSession(c *connection) *session {
	return &session{c: c, statements: map[string]*statement{}, portals: map[string]*portal{}, digest: sha256.New()}
}

// observe records the work one message the client sent asks for, kind its type byte and body the
// rest after its length, and follows what it does to the client's statements and portals. It
// keeps nothing of body, which the caller reuses.
func (s *session) observe(kind byte, body []byte) {
	if s.copying && kind != 'd' && kind != 'c' && kind != 'f' {
		s.endCopy("unfinished")
	}
	m := fields{rest: body}
	switch kind {
	case 'Q':
		sql := m.cstring()
		if !m.whole() {
			s.malformed("Query", body)
			return
		}
		s.endPortal("")
		delete(s.statements, "")
		s.c.record("query: " + sql)
	case 'P':
		name, sql := m.cstring(), m.cstring()
		types := make([]string, m.count())
		for i := range types {
			types[i] = strconv.FormatUint(uint64(uint32(m.int32())), 10)
		}
		if !m.whole() {
			s.malformed("Parse", body)
			return
		}
		if name == "" || s.statements[name] == nil {
			s.statements[name] = &statement{sql: sql}
		}
		record := "parse"
		if len(types) > 0 {
			record += " (types " + strings.Join(types, ", ") + ")"
		}
		s.c.record(record + ": " + sql)
	case 'B':
		name, statementName := m.cstring(), m.cstring()
		binding := bindingOf(&m)
		if !m.whole() {
			s.malformed("Bind", body)
			return
		}
		p := &portal{statement: s.statements[statementName], name: statementName, binding: binding}
		if name != "" && s.portals[name] != nil {
			s.c.record(p.text("bind, never executed", ""))
			return
		}
		s.endPortal(name)
		s.portals[name] = p
	case 'E':
		name := m.cstring()
		limit := ""
		if rows := m.int32(); rows != 0 {
			limit = fmt.Sprintf(" limit %d", rows)
		}
		if !m.whole() {
			s.malformed("Execute", body)
			return
		}
		p := s.portals[name]
		if p == nil {
			s.c.record("execute of no portal " + strconv.Quote(name) + limit)
			return
		}
		p.executed = true
		s.c.record(p.text("execute", limit))
	case 'C':
		what, name := m.octet(), m.cstring()
		if !m.whole() {
			s.malformed("Close", body)
			return
		}
		switch what {
		case 'S':
			closed := s.statements[name]
			delete(s.statements, name)
			if closed == nil {
				return
			}
			for _, portalName := range s.portalNames() {
				if s.portals[portalName].statement == closed {
					s.endPortal(portalName)
				}
			}
		case 'P':
			s.endPortal(name)
		}
	case 'F':
		function := uint32(m.int32())
		var b strings.Builder
		fmt.Fprintf(&b, "call function %d", function)
		writeValues(&b, &m)
		writeResults(&b, []int16{m.int16()})
		if !m.whole() {
			s.malformed("FunctionCall", body)
			return
		}
		s.c.record(b.String())
	case 'd':
		s.copying = true
		s.copied += len(body)
		s.digest.Write(body)
	case 'c':
		s.endCopy("done")
	case 'f':
		reason := m.cstring()
		if !m.whole() {
			s.malformed("CopyFail", body)
			return
		}
		s.endCopy("failed: " + strconv.Quote(reason))
	}
}

// finish records what the connection's end leaves: COPY data no CopyDone or CopyFail ended, and
// each portal the client bound and never executed, by name.
func (s *session) finish() {
	if s.copying {
		s.endCopy("unfinished")
	}
	for _, name := range s.portalNames() {
		s.endPortal(name)
	}
}

// endPortal ends the portal name, if there is one, recording it where the client never executed it.
func (s *session) endPortal(name string) {
	p := s.portals[name]
	if p == nil {
		return
	}
	delete(s.portals, name)
	if !p.executed {
		s.c.record(p.text("bind, never executed", ""))
	}
}

// portalNames is the names of the client's portals, sorted, so what is recorded of them is in one
// order from run to run.
func (s *session) portalNames() []string {
	names := make([]string, 0, len(s.portals))
	for name := range s.portals {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// endCopy records the COPY data the client sent since the last one ended, how it ended.
func (s *session) endCopy(how string) {
	s.c.record(fmt.Sprintf("copy in: %d bytes, sha256 %x, %s", s.copied, s.digest.Sum(nil), how))
	s.copying, s.copied = false, 0
	s.digest.Reset()
}

// malformed records a message of kind that does not read as its kind is written, which the server
// refuses.
func (s *session) malformed(kind string, body []byte) {
	s.c.record(fmt.Sprintf("malformed %s message, %d bytes, sha256 %x", kind, len(body), sha256.Sum256(body)))
}

// text is what is recorded of p: verb, p's binding, then limit, and the SQL text of the statement
// p binds, or the name of the statement the client bound and had not prepared.
func (p *portal) text(verb, limit string) string {
	if p.statement == nil {
		return verb + p.binding + limit + " of no statement " + strconv.Quote(p.name)
	}
	return verb + p.binding + limit + ": " + p.statement.sql
}

// bindingOf reads a Bind's parameter format codes, values and result format codes from m and
// answers how the record shows them: each value by its number, as writeValues writes it, and the
// result formats where any is not text.
func bindingOf(m *fields) string {
	var b strings.Builder
	writeValues(&b, m)
	writeResults(&b, m.int16s())
	return b.String()
}

// writeValues reads the format codes and values of a Bind's parameters, or of a FunctionCall's
// arguments, from m, and writes each value in parentheses after its number. A value's format is
// text where the message gives no format code, the one code where it gives one, and the value's own
// where it gives one per value; where it gives another number of codes, which the server refuses,
// the codes follow the values. A NULL is written null; a value in text format as textLiteral writes
// it; a value in binary format as "binary" and its bytes as writeBytes writes them; and a value of
// any other format code as "format", the code and its bytes as writeBytes writes them.
func writeValues(b *strings.Builder, m *fields) {
	formats := m.int16s()
	n := m.count()
	for i := range n {
		if i == 0 {
			b.WriteString(" (")
		} else {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "$%d = ", i+1)
		length := m.int32()
		if length == -1 {
			b.WriteString("null")
			continue
		}
		value := m.take(int(length))
		var format int16
		switch {
		case len(formats) == 1:
			format = formats[0]
		case i < len(formats):
			format = formats[i]
		}
		switch format {
		case 0:
			b.WriteString(textLiteral(value))
		case 1:
			b.WriteString("binary ")
			writeBytes(b, value)
		default:
			fmt.Fprintf(b, "format %d ", format)
			writeBytes(b, value)
		}
	}
	if n > 0 {
		b.WriteString(")")
	}
	if len(formats) > 1 && len(formats) != n {
		fmt.Fprintf(b, " formats %v", formats)
	}
}

// textLiteral is text as a Go string literal with each single quote written \x27, so that no text
// reads as part of an SQL literal, Normalize replaces only a generated suffix after an underscore
// and a time in it, a number keeps its digits, and the comparison numbers a version-4 UUID in it.
func textLiteral[T string | []byte](text T) string {
	return strings.ReplaceAll(strconv.Quote(string(text)), "'", `\x27`)
}

// minPrintableRun is the fewest printable ASCII bytes in a row that writeBytes writes as text.
const minPrintableRun = 8

// writeBytes writes value's length and value: a value of 2, 4 or 8 bytes as the signed big-endian
// integer it holds, which is how int2, int4 and int8 are sent, and any other as its bytes in order,
// in brackets: each run of minPrintableRun or more printable ASCII bytes (0x20 to 0x7e), as long as
// it runs, as one literal as textLiteral writes it, and every other byte as its number in decimal,
// never as hex digits Normalize could replace. So the text in a binary value, an element of a
// text[] array among them, reads as a text value does, and what is written gives back each byte.
func writeBytes(b *strings.Builder, value []byte) {
	switch len(value) {
	case 2:
		fmt.Fprintf(b, "2 bytes %d", int16(binary.BigEndian.Uint16(value)))
	case 4:
		fmt.Fprintf(b, "4 bytes %d", int32(binary.BigEndian.Uint32(value)))
	case 8:
		fmt.Fprintf(b, "8 bytes %d", int64(binary.BigEndian.Uint64(value)))
	default:
		unit := "bytes"
		if len(value) == 1 {
			unit = "byte"
		}
		fmt.Fprintf(b, "%d %s [", len(value), unit)
		for i := 0; i < len(value); {
			if i > 0 {
				b.WriteByte(' ')
			}
			end := i
			for end < len(value) && ' ' <= value[end] && value[end] <= '~' {
				end++
			}
			if end-i >= minPrintableRun {
				b.WriteString(textLiteral(value[i:end]))
				i = end
				continue
			}
			b.WriteString(strconv.Itoa(int(value[i])))
			i++
		}
		b.WriteByte(']')
	}
}

// writeResults writes the result format codes a Bind or FunctionCall asks for, where any is not
// text: "results binary" for the one code 1, and the codes otherwise.
func writeResults(b *strings.Builder, codes []int16) {
	if !slices.ContainsFunc(codes, func(code int16) bool { return code != 0 }) {
		return
	}
	if len(codes) == 1 && codes[0] == 1 {
		b.WriteString(" results binary")
		return
	}
	fmt.Fprintf(b, " results %v", codes)
}

// fields reads the fields of one message's body in order. A read past the body's end, or of a
// negative count or length, marks the body short, and every read after it answers zero.
type fields struct {
	rest  []byte
	short bool
}

// take reads the next n bytes.
func (f *fields) take(n int) []byte {
	if f.short || n < 0 || n > len(f.rest) {
		f.short = true
		return nil
	}
	b := f.rest[:n:n]
	f.rest = f.rest[n:]
	return b
}

// octet reads one byte.
func (f *fields) octet() byte {
	b := f.take(1)
	if f.short {
		return 0
	}
	return b[0]
}

// int16 reads a big-endian int16.
func (f *fields) int16() int16 {
	b := f.take(2)
	if f.short {
		return 0
	}
	return int16(binary.BigEndian.Uint16(b))
}

// int32 reads a big-endian int32.
func (f *fields) int32() int32 {
	b := f.take(4)
	if f.short {
		return 0
	}
	return int32(binary.BigEndian.Uint32(b))
}

// count reads an int16 that counts the fields after it.
func (f *fields) count() int {
	n := f.int16()
	if n < 0 {
		f.short = true
		return 0
	}
	return int(n)
}

// int16s reads a count and that many int16s.
func (f *fields) int16s() []int16 {
	codes := make([]int16, f.count())
	for i := range codes {
		codes[i] = f.int16()
	}
	return codes
}

// cstring reads text ended by a zero byte.
func (f *fields) cstring() string {
	i := bytes.IndexByte(f.rest, 0)
	if f.short || i < 0 {
		f.short = true
		return ""
	}
	text := string(f.rest[:i])
	f.rest = f.rest[i+1:]
	return text
}

// whole reports whether every read was in the body and the reads took all of it, as the server
// requires of a message.
func (f *fields) whole() bool { return !f.short && len(f.rest) == 0 }
