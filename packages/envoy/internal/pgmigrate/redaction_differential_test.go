package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

var alphabet = []string{
	"'", "''", `\`, `\'`, `"`, "--", "/*", "*/", "\n", " ", "$t$", "$", "1", ",",
	"B'", "X'", "N'", "E'", "U&'", "a", ".", "..", "e",
	"_", "\r", `\xff`, `\ud83d`, `\udc00`, `\udc00'`, `\u0000`, "0x", "0o", "0b", bigParameter, opCharRun,
}

var (
	bigParameter = "$9999999999"
	opCharRun    = strings.Repeat("@", 16)
	longOperator = strings.Repeat(opCharRun, 4)
)

const (
	marker            = "zqz"
	markerReplacement = ")))"
)

func (r reading) isName(from, to int) bool {
	for _, token := range r.tokens {
		if token.kind == sqlQuotedIdentifier && token.start < to && from < token.end {
			return true
		}
	}
	return false
}

func (r reading) hides(from, to int) bool {
	if r.failure >= 0 && r.failure < to {
		return true
	}
	for _, token := range r.tokens {
		if token.kind.opaque() && token.start < to && from < token.end {
			return true
		}
	}
	return false
}

func (r reading) same(other reading) bool {
	if r.failure != other.failure {
		return false
	}
	mine, theirs := r.tokens, other.tokens
	for {
		mine, theirs = fromOpaque(mine), fromOpaque(theirs)
		if len(mine) == 0 || len(theirs) == 0 {
			return len(mine) == len(theirs)
		}
		if mine[0] != theirs[0] {
			return false
		}
		mine, theirs = mine[1:], theirs[1:]
	}
}

func fromOpaque(tokens []sqlToken) []sqlToken {
	for len(tokens) > 0 && !tokens[0].kind.opaque() {
		tokens = tokens[1:]
	}
	return tokens
}

const corpusDepth = 4

// TestRedactionPrintsNoHiddenByte checks the invariant redactedQuery exists for: no byte a
// reading holds inside a literal or a comment, and no byte past the one scan.l refused a reading
// on, survives it. Where the two readings agree and neither is refused it checks the other
// direction too: a marker neither hides is shape, and shape is what the report keeps.
//
// It reads the corpus in shards (eachShardGap), each a parallel subtest of one group
// (hiddenBytesOfShard), so that no leaf runs long. A leaf lexes each text once at each setting:
// it reads both readings for its own checks and hands the same two to redactedQuery's loop
// (redactReadings), whose output is redactedQuery's. The test's own function walks no text and
// reads none: it adds up what the shards counted (hiddenByteCounts.add), checks the sums and
// reports them.
func TestRedactionPrintsNoHiddenByte(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("reads a corpus of millions of texts twice over")
	}
	shards := make([]*hiddenByteCounts, corpusShards)
	if !t.Run("corpus", func(t *testing.T) {
		inParallel(t, "shards", len(shards), func(_ *testing.T, shard int) {
			shards[shard] = hiddenBytesOfShard(shard)
		})
	}) {
		return
	}
	found := newHiddenByteCounts()
	for _, shard := range shards {
		found.add(shard)
	}
	n, refusedTexts, hiddenTexts, leaked := found.texts, found.refused, found.hidden, found.leaked
	agreedTexts, overHidden := found.agreed, found.overHidden
	t.Logf("corpus: %d texts of up to %d pieces, %d refused by scan.l under one reading or the other", n, corpusDepth, refusedTexts)
	t.Logf("%d texts hold the marker inside a literal, inside a comment, or past a refusal; %d printed it", hiddenTexts, leaked)
	for _, e := range found.leaks.lines {
		t.Logf("  leak: %s", e)
	}
	t.Logf("%d texts both readings read alike and neither is refused and the marker is shape; %d lost it", agreedTexts, overHidden)
	for _, e := range found.swallowed.lines {
		t.Logf("  swallowed: %s", e)
	}
	if hiddenTexts+agreedTexts < 500_000 {
		t.Fatalf("the corpus holds the marker hidden in %d texts and as shape in %d, %d together of %d: it has collapsed and these checks have nothing left to fail on", hiddenTexts, agreedTexts, hiddenTexts+agreedTexts, n)
	}
	if leaked > 0 {
		t.Errorf("%d texts printed a marker a reading holds inside a literal, inside a comment, or past a refusal", leaked)
	}
	if overHidden > 0 {
		t.Errorf("%d texts lost a marker both readings read as shape", overHidden)
	}
}

type hiddenByteCounts struct {
	texts, refused, hidden, leaked, agreed, overHidden int
	leaks, swallowed                                   firstLines
}

func newHiddenByteCounts() *hiddenByteCounts {
	return &hiddenByteCounts{leaks: firstLines{limit: 20}, swallowed: firstLines{limit: 20}}
}

func hiddenBytesOfShard(shard int) *hiddenByteCounts {
	c := newHiddenByteCounts()
	eachShardGap(shard, func(pieces []string, gap int) {
		text := withMarker(pieces, gap)
		c.texts++
		at := strings.Index(text, marker)
		on, off := readingOf(text, true), readingOf(text, false)
		if on.failure >= 0 || off.failure >= 0 {
			c.refused++
		}
		redacted := redactReadings(text, on, off)
		printed := strings.Contains(redacted, marker)
		if on.hides(at, at+len(marker)) || off.hides(at, at+len(marker)) {
			c.hidden++
			if printed {
				c.leaked++
				c.leaks.add(fmt.Sprintf("%q -> %q", text, redacted))
			}
			return
		}
		if on.same(off) && on.failure < 0 {
			c.agreed++
			if !printed {
				c.overHidden++
				c.swallowed.add(fmt.Sprintf("%q -> %q", text, redacted))
			}
		}
	})
	return c
}

func (c *hiddenByteCounts) add(shard *hiddenByteCounts) {
	c.texts += shard.texts
	c.refused += shard.refused
	c.hidden += shard.hidden
	c.leaked += shard.leaked
	c.agreed += shard.agreed
	c.overHidden += shard.overHidden
	c.leaks.addAll(shard.leaks)
	c.swallowed.addAll(shard.swallowed)
}

type answer struct {
	failed   bool
	sqlstate string
	position int32
	message  string
	columns  string
}

func (a answer) shape() string {
	return fmt.Sprintf("%v/%s/%d/%s", a.failed, a.sqlstate, a.position, a.columns)
}

func (a answer) agrees(b answer, aWord, bWord string) bool {
	return a.shape() == b.shape() &&
		strings.ReplaceAll(a.message, aWord, "@") == strings.ReplaceAll(b.message, bWord, "@")
}

type sampleConn struct {
	conn     net.Conn
	frontend *pgproto3.Frontend
}

func dialSample(t *testing.T, ctx context.Context, url, setting string) *sampleConn {
	t.Helper()
	config, err := pgconn.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse the URL of the test's database: %v", err)
	}
	config.RuntimeParams["options"] = "-c standard_conforming_strings=" + setting
	conn, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if running := conn.ParameterStatus("standard_conforming_strings"); running != setting {
		conn.Close(ctx)
		t.Fatalf("standard_conforming_strings is %q, want %q", running, setting)
	}
	hijacked, err := conn.Hijack()
	if err != nil {
		conn.Close(ctx)
		t.Fatalf("take the connection off pgconn: %v", err)
	}
	c := &sampleConn{conn: hijacked.Conn, frontend: hijacked.Frontend}
	t.Cleanup(c.close)
	return c
}

func (c *sampleConn) close() {
	c.frontend.Send(&pgproto3.Terminate{})
	c.frontend.Flush()
	c.conn.Close()
}

const (
	pipelineWindow = 64
	pipelineBatch  = 16
)

func (c *sampleConn) send(statements []string, credits, stop <-chan struct{}) error {
	var query pgproto3.Query
	for batch := range slices.Chunk(statements, pipelineBatch) {
		for range batch {
			select {
			case <-credits:
			case <-stop:
				return nil
			}
		}
		for _, statement := range batch {
			query.String = statement
			c.frontend.Send(&query)
		}
		if err := c.frontend.Flush(); err != nil {
			c.conn.Close()
			return err
		}
	}
	return nil
}

func (c *sampleConn) read(statement string) (answer, error) {
	var columns strings.Builder
	var failure *pgconn.PgError
	for {
		msg, err := c.frontend.Receive()
		if err != nil {
			return answer{}, fmt.Errorf("read the answer to %q: %w", statement, err)
		}
		switch msg := msg.(type) {
		case *pgproto3.RowDescription:
			for _, field := range msg.Fields {
				fmt.Fprintf(&columns, "%s:%d,", field.Name, field.DataTypeOID)
			}
		case *pgproto3.ErrorResponse:
			if failure == nil {
				failure = pgconn.ErrorResponseToPgError(msg)
			}
		case *pgproto3.ReadyForQuery:
			if failure != nil {
				return answer{failed: true, sqlstate: failure.Code, position: failure.Position, message: failure.Message}, nil
			}
			return answer{columns: columns.String()}, nil
		case *pgproto3.DataRow, *pgproto3.CommandComplete, *pgproto3.NoticeResponse,
			*pgproto3.ParameterStatus, *pgproto3.NotificationResponse:
		default:
			return answer{}, fmt.Errorf("the server answered %q with a %T, which no statement of this sample is answered with", statement, msg)
		}
	}
}

func askAll(t *testing.T, conns [2]*sampleConn, settings [2]string, statements [2][]string) [2][]answer {
	t.Helper()
	stop := make(chan struct{})
	var credits [2]chan struct{}
	var sends sync.WaitGroup
	var sent [2]error
	for i, conn := range conns {
		credits[i] = make(chan struct{}, pipelineWindow)
		for range pipelineWindow {
			credits[i] <- struct{}{}
		}
		sends.Go(func() {
			if err := conn.send(statements[i], credits[i], stop); err != nil {
				sent[i] = fmt.Errorf("send under standard_conforming_strings=%s: %w", settings[i], err)
			}
		})
	}
	answers := [2][]answer{make([]answer, len(statements[0])), make([]answer, len(statements[1]))}
	var read error
	for k := 0; read == nil && k < max(len(statements[0]), len(statements[1])); k++ {
		for i, conn := range conns {
			if k >= len(statements[i]) {
				continue
			}
			var err error
			if answers[i][k], err = conn.read(statements[i][k]); err != nil {
				read = fmt.Errorf("under standard_conforming_strings=%s: %w", settings[i], err)
				break
			}
			credits[i] <- struct{}{}
		}
	}
	if read != nil {
		close(stop)
		for _, conn := range conns {
			conn.conn.Close()
		}
	}
	testwait.Returns(t, "the sends of this chunk's statements to return", sends.Wait)
	if err := errors.Join(read, sent[0], sent[1]); err != nil {
		t.Fatalf("ask the server: %v", err)
	}
	return answers
}

type verdict struct {
	token           bool
	conclusive      bool
	coversFrom      int
	name            bool
	failed, lexical bool
	class           *scanlError
}

type scanlError struct {
	message string

	yyerror bool

	shared bool

	sample string

	unformable string

	reaches func(text string) bool
}

var scanlErrors = []scanlError{
	{message: "unterminated /* comment", yyerror: true, sample: "select /* " + marker},
	{message: "unterminated bit string literal", yyerror: true, sample: "select B'" + marker},
	{message: "unterminated hexadecimal string literal", yyerror: true, sample: "select X'" + marker},
	{message: "unterminated quoted string", yyerror: true, sample: "select '" + marker},
	{message: "unterminated dollar-quoted string", yyerror: true, sample: "select $t$" + marker},
	{message: "unterminated quoted identifier", yyerror: true, sample: `select "` + marker},
	{message: "zero-length delimited identifier", yyerror: true, sample: `select "",` + marker},
	{message: "unsafe use of string constant with Unicode escapes", sample: "select U&'" + marker + "'"},
	{message: "unsafe use of \\' in a string literal",
		unformable: "<xe>{xeescape} raises it only with backslash_quote off, and both this server and the transcription take that setting at its default"},
	{message: "trailing junk after numeric literal", yyerror: true, sample: "select 1" + marker},
	{message: "trailing junk after parameter", yyerror: true, sample: "select $1" + marker},
	{message: "invalid hexadecimal integer", yyerror: true, sample: "select 0x," + marker},
	{message: "invalid octal integer", yyerror: true, sample: "select 0o," + marker},
	{message: "invalid binary integer", yyerror: true, sample: "select 0b," + marker},
	{message: "operator too long", yyerror: true, sample: "select " + longOperator + " " + marker,
		reaches: func(text string) bool { return strings.Contains(text, longOperator) }},
	{message: "parameter number too large", yyerror: true, sample: "select " + bigParameter + "," + marker},
	{message: "invalid byte sequence for encoding", sample: `select e'\xff',` + marker},
	{message: "invalid Unicode surrogate pair", yyerror: true, sample: "select E'\\ud83d\r\\udc00'" + marker},
	{message: "invalid Unicode escape value", yyerror: true, sample: `select E'\U00110000',` + marker},
	{message: "invalid Unicode escape", shared: true, sample: `select E'\u12',` + marker},
}

func refusalClass(message string) (*scanlError, bool) {
	found := -1
	for i := range scanlErrors {
		if !strings.HasPrefix(message, scanlErrors[i].message) {
			continue
		}
		if found < 0 || len(scanlErrors[i].message) > len(scanlErrors[found].message) {
			found = i
		}
	}
	if found < 0 {
		return nil, false
	}
	return &scanlErrors[found], scanlErrors[found].raisedByLexer(message)
}

func (e scanlError) raisedByLexer(message string) bool {
	if e.shared {
		return false
	}
	if !e.yyerror {
		return true
	}
	return strings.HasSuffix(message, " at end of input") ||
		(strings.Contains(message, " at or near \"") && strings.HasSuffix(message, "\""))
}

func byteOffset(text string, position int32) int {
	left := int(position) - 1
	for at := range text {
		if left == 0 {
			return at
		}
		left--
	}
	return len(text)
}

func probe(text string, ours reading, answered answer) verdict {
	at := strings.Index(text, marker)
	out := verdict{failed: answered.failed, name: ours.isName(at, at+len(marker)), coversFrom: -1}
	if answered.failed {
		out.class, out.lexical = refusalClass(answered.message)
	}
	refusedAt := -1
	if answered.failed && answered.position > 0 {
		refusedAt = byteOffset(text, answered.position)
	}
	if out.lexical && refusedAt >= 0 && refusedAt < at+len(marker) {
		out.coversFrom = refusedAt
		return out
	}
	if answered.failed && refusedAt < at+len(marker) {
		return out
	}
	out.conclusive = true
	return out
}

func replacedMarker(text string) string {
	return strings.Replace(text, marker, markerReplacement, 1)
}

func fixtureServer(t *testing.T, skip string) string {
	t.Helper()
	raw := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if raw == "" {
		testdb.SkipOutsideCI(t, "%s", skip)
	}
	adminURL, err := url.Parse(raw)
	if err != nil {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is not a URL")
	}
	adminURL.Path = "/postgres"
	return adminURL.String()
}

// TestRedactionAgainstServerOutcomes holds the transcription to a real PostgreSQL by outcome,
// never by reading what a message says about the marker: a text whose answer does not change
// when the marker changes is a text whose marker that server never read as a token, and
// redactedQuery may not print it; a text whose answer changes under both settings is one where
// the marker is shape under both, and shape is what the report is for, so it must survive.
// Neither half asks our own reading anything, which is the point: a reading that hides too
// little and a reading that hides too much are both wrong against the same oracle, and a search
// that excused itself with its own model would catch neither. It also checks the two halves of
// the refusal rule: what our reading refuses the server must refuse, and what the server's own
// lexer refuses our reading must refuse.
//
// And where that lexer refused a text on the marker's byte or an earlier one, the text is not
// dropped as one the server stopped too early to answer for: it is the class Rule R exists for,
// so what the server says is where its lexer stopped and what this leg checks is that
// redactedQuery covered the marker from there. That clause reads nothing of our own reading -
// not its refusal, not its spans - so no fault in the reading can quiet it; it is not, though,
// the clause that catches most of a refusal missing from the transcription, as the measurement
// this file's header records. What both of them rest on is the suffix rule of scanlErrors: take
// scan.l's "invalid Unicode surrogate pair" out of the lexical set and a reading that recovers
// from a carriage return inside E'\ud83d…\udc00' rather than refusing prints the marker that
// follows the literal, with both clauses silent on it.
//
// It runs as three groups of parallel subtests, one after the other, so that no leaf runs long:
// two that build the sample from the corpus shard by shard (serverSample), and one that asks the
// server about it in chunks (askChunk), each chunk on connections of its own to a database of the
// test's own. The test's own function walks no text, reads none and asks the server nothing: it
// adds up what the chunks counted (serverCounts.add), checks the sums and reports them.
func TestRedactionAgainstServerOutcomes(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("asks a server about thousands of statements")
	}
	server := fixtureServer(t, "DISPATCH_TEST_DATABASE_URL must be set")
	settings := [2]string{"on", "off"}
	sample := serverSample(t)
	parts := slices.Collect(slices.Chunk(sample, sampleChunk))
	chunks := make([]*serverCounts, len(parts))
	if !t.Run("ask", func(t *testing.T) {
		url := testdb.DatabaseOn(t, server, "", "pgmigrate_redaction")
		inParallel(t, "chunks", len(chunks), func(t *testing.T, chunk int) {
			chunks[chunk] = askChunk(t, url, settings, parts[chunk])
		})
	}) {
		return
	}
	found := newServerCounts()
	for _, chunk := range chunks {
		found.add(chunk)
	}
	asked, covered, inconclusive, named := found.asked, found.covered, found.inconclusive, found.named
	ran, ranTexts, tally := found.ran, found.ranTexts, found.tally
	refusedByUs, refusalSpurious, refusalMissing := found.refusedByUs, found.refusalSpurious, found.refusalMissing
	leaked, uncovered, shape, lost := found.leaked, found.uncovered, found.shape, found.lost
	refusals, leaks, losses := found.refusals.lines, found.leaks.lines, found.losses.lines
	t.Logf("server: %d of %d (text, setting) pairs settled by outcome, %d settled by the byte the server's own lexer stopped on, %d inconclusive (refused at a byte of the marker or before it with its lexer unnamed, or refused with no position), %d where the marker is inside a quoted identifier", asked, len(settings)*len(sample), covered, inconclusive, named)
	t.Logf("%d of those pairs are statements the server ran, the pairs whose answers this leg can compare a success over, and %d different statements among them", ran, len(ranTexts))
	if asked+covered < 10_000 {
		t.Fatalf("the sample settled %d (text, setting) pairs by outcome and %d by the byte the server's own lexer stopped on, %d together: the corpus has collapsed and this leg has nothing left to fail on", asked, covered, asked+covered)
	}
	if len(ranTexts) < 1_000 {
		t.Fatalf("the server ran %d different statements of this sample over %d (text, setting) pairs, under this floor of 1,000 statements, where the sample reached 3,431 over 6,264 when the floor was set: the successes this leg compared are too few a set of texts to say anything about the reading", len(ranTexts), ran)
	}
	if ran >= 2*len(ranTexts) {
		t.Errorf("the server ran %d (text, setting) pairs over %d different statements, exactly twice or more: no statement of this sample ran under one setting only, where the corpus gives 598 of them at the head this was measured at. A sweep that lost a setting does that, and so does a reading that takes the server's successes for refusals", ran, len(ranTexts))
	}
	var unformed, unraised, byName, byStride []string
	t.Logf("a fixed statement is asked under both settings, so it contributes exactly two hits where it raises its class under both and one where only one setting raises it; a class whose hits are its fixed statement's alone is a class the corpus never formed, which is its generated count below reading 0")
	t.Logf("refusals the server raised, by class, counting the hits of the texts the corpus built apart from the hits of the class's own fixed statement. A hit is one the lexer raised; a row marked shared is one the grammar raises in the same words in the same form, where no message tells the two apart and the count holds both:")
	for i := range scanlErrors {
		class := &scanlErrors[i]
		hits := tally[class]
		label := class.message
		if class.shared {
			label += " (shared with the grammar)"
		}
		if class.unformable != "" {
			t.Logf("  %-62s not formed here: %s", label, class.unformable)
			continue
		}
		t.Logf("  %-62s generated %d, fixed %d", label, hits.generated, hits.fixed)
		switch {
		case hits.generated == 0:
			t.Logf("  %-62s rests on its fixed text, not on the search", "")
			unformed = append(unformed, class.message)
		case class.reaches != nil:
			byName = append(byName, class.message)
		default:
			byStride = append(byStride, class.message)
		}
		if class.sample != "" && !hits.raised {
			unraised = append(unraised, fmt.Sprintf("%q, for %q: %s", class.sample, class.message, strings.Join(hits.saw, "; ")))
		}
	}
	t.Logf("%d classes the sample takes a text of the corpus for by name, the corpus forming too few of them for the stride to land on one: %s", len(byName), strings.Join(byName, "; "))
	t.Logf("%d classes the stride's own picks cover: %s", len(byStride), strings.Join(byStride, "; "))
	t.Logf("%d (text, setting) pairs our reading refuses; %d the server ran anyway, %d the server's own lexer refused and ours did not", refusedByUs, refusalSpurious, refusalMissing)
	for _, e := range refusals {
		t.Logf("  refusal: %s", e)
	}
	t.Logf("markers the server never read as a token and redactedQuery printed: %d; markers past the byte its lexer stopped on and printed: %d", leaked, uncovered)
	for _, e := range leaks {
		t.Logf("  leak: %s", e)
	}
	t.Logf("%d texts hold a marker the server read as a token of its own under both settings; %d lost it", shape, lost)
	for _, e := range losses {
		t.Logf("  lost: %s", e)
	}
	if leaked > 0 {
		t.Errorf("%d markers printed that the server never read as a token", leaked)
	}
	if uncovered > 0 {
		t.Errorf("%d markers printed at or past the byte the server's own lexer refused the text on", uncovered)
	}
	if lost > 0 {
		t.Errorf("%d markers dropped that the server read as a token of its own under both settings", lost)
	}
	if refusalSpurious > 0 || refusalMissing > 0 {
		t.Errorf("%d refusals our reading invented, %d the server's own lexer raised and our reading did not", refusalSpurious, refusalMissing)
	}
	if len(unraised) > 0 {
		t.Errorf("%d of scanlErrors' fixed texts did not raise their own class, so they stand for nothing the tally counts: %s", len(unraised), strings.Join(unraised, "; "))
	}
	if len(unformed) > 0 {
		t.Errorf("no text the corpus built made the server raise %d of scan.l's refusals, so nothing but their fixed texts stands for them and this search says nothing about them: %s", len(unformed), strings.Join(unformed, "; "))
	}
}

func raisedWhat(v verdict) string {
	switch {
	case !v.failed:
		return "ran without error"
	case v.class == nil:
		return "refused in words no rule of scan.l raises"
	case v.lexical:
		return fmt.Sprintf("refused with %q from the lexer", v.class.message)
	default:
		return fmt.Sprintf("refused with %q, which this message does not show the lexer raised", v.class.message)
	}
}

type classTally struct {
	generated int
	fixed     int
	raised    bool
	saw       []string
}

type sampleText struct {
	text  string
	class *scanlError
}

const sampleStride = 97

func serverSample(t *testing.T) []sampleText {
	markers := make([]shardMarkers, corpusShards)
	t.Run("classify", func(t *testing.T) {
		inParallel(t, "shards", corpusShards, func(_ *testing.T, shard int) {
			markers[shard] = markShard(shard)
		})
	})
	starts := make([]markerCounts, corpusShards)
	reached := make([]string, len(scanlErrors))
	var before markerCounts
	for shard, c := range markers {
		starts[shard] = before
		before.hidden += c.markers.hidden
		before.shape += c.markers.shape
		for i, statement := range c.reached {
			if reached[i] == "" {
				reached[i] = statement
			}
		}
	}
	strides := make([]shardStride, corpusShards)
	t.Run("stride", func(t *testing.T) {
		inParallel(t, "shards", corpusShards, func(_ *testing.T, shard int) {
			strides[shard] = strideOfShard(shard, markers[shard].hides, starts[shard], reached)
		})
	})
	seeded := []string{
		"select '" + marker + "'",
		"select 1 as " + marker,
		"select 1 /* " + marker + " */",
	}
	size := len(seeded) + len(scanlErrors) + len(reached)
	for _, stride := range strides {
		size += len(stride.statements)
	}
	sample := make([]sampleText, 0, size)
	for _, ran := range seeded {
		sample = append(sample, sampleText{text: ran})
	}
	for i := range scanlErrors {
		if class := &scanlErrors[i]; class.sample != "" {
			sample = append(sample, sampleText{text: class.sample, class: class})
		}
	}
	took := make([]bool, len(reached))
	for _, stride := range strides {
		for _, statement := range stride.statements {
			sample = append(sample, sampleText{text: statement})
		}
		for i, kept := range stride.took {
			took[i] = took[i] || kept
		}
	}
	for i, statement := range reached {
		if statement != "" && !took[i] {
			sample = append(sample, sampleText{text: statement})
		}
	}
	return sample
}

func inParallel(t *testing.T, name string, n int, each func(t *testing.T, i int)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		for i := range n {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				each(t, i)
			})
		}
	})
}

var corpusShards = len(alphabet) * len(alphabet)

func eachShardGap(shard int, visit func(pieces []string, gap int)) {
	pieces := make([]string, 0, corpusDepth)
	gaps := func() {
		for gap := 0; gap <= len(pieces); gap++ {
			visit(pieces, gap)
		}
	}
	pieces = append(pieces, alphabet[shard/len(alphabet)])
	if shard%len(alphabet) == 0 {
		gaps()
	}
	var build func()
	build = func() {
		gaps()
		if len(pieces) == corpusDepth {
			return
		}
		for _, piece := range alphabet {
			pieces = append(pieces, piece)
			build()
			pieces = pieces[:len(pieces)-1]
		}
	}
	pieces = append(pieces, alphabet[shard%len(alphabet)])
	build()
}

func withMarker(pieces []string, gap int) string {
	size := len(marker)
	for _, piece := range pieces {
		size += len(piece)
	}
	var text strings.Builder
	text.Grow(size)
	for _, piece := range pieces[:gap] {
		text.WriteString(piece)
	}
	text.WriteString(marker)
	for _, piece := range pieces[gap:] {
		text.WriteString(piece)
	}
	return text.String()
}

func sampleStatement(pieces []string, gap int) string {
	return "select " + withMarker(pieces, gap)
}

type markerCounts struct {
	hidden, shape int
}

type shardMarkers struct {
	hides   []bool
	markers markerCounts
	reached []string
}

func markShard(shard int) shardMarkers {
	c := shardMarkers{reached: make([]string, len(scanlErrors))}
	eachShardGap(shard, func(pieces []string, gap int) {
		statement := sampleStatement(pieces, gap)
		for i := range scanlErrors {
			if scanlErrors[i].reaches != nil && c.reached[i] == "" && scanlErrors[i].reaches(statement) {
				c.reached[i] = statement
			}
		}
		at := strings.Index(statement, marker)
		hides := readingHidesMarker(statement, at, true) || readingHidesMarker(statement, at, false)
		c.hides = append(c.hides, hides)
		if hides {
			c.markers.hidden++
		} else {
			c.markers.shape++
		}
	})
	return c
}

func readingHidesMarker(statement string, at int, standardConformingStrings bool) bool {
	end := at + len(marker)
	hidden := false
	failure := lexSQL(statement, standardConformingStrings, func(token sqlToken) {
		if token.kind.opaque() && token.start < end && at < token.end {
			hidden = true
		}
	}, nil)
	return hidden || (failure >= 0 && failure < end)
}

type shardStride struct {
	statements []string
	took       []bool
}

func strideOfShard(shard int, hides []bool, start markerCounts, reached []string) shardStride {
	s := shardStride{took: make([]bool, len(reached))}
	next := 0
	eachShardGap(shard, func(pieces []string, gap int) {
		index := &start.shape
		if hides[next] {
			index = &start.hidden
		}
		next++
		kept := *index%sampleStride == 0
		*index++
		if !kept {
			return
		}
		statement := sampleStatement(pieces, gap)
		s.statements = append(s.statements, statement)
		for i, first := range reached {
			if first == statement {
				s.took[i] = true
			}
		}
	})
	return s
}

const sampleChunk = 400

func askChunk(t *testing.T, url string, settings [2]string, entries []sampleText) *serverCounts {
	ctx := context.Background()
	var conns [2]*sampleConn
	for i, setting := range settings {
		conns[i] = dialSample(t, ctx, url, setting)
	}
	texts := make([]string, len(entries))
	for k, entry := range entries {
		texts[k] = entry.text
	}
	answered := askAll(t, conns, settings, [2][]string{texts, texts})
	ours := make([][2]reading, len(entries))
	redacted := make([]string, len(entries))
	verdicts := make([][2]verdict, len(entries))
	var replaced [2][]string
	var conclusive [2][]int
	for k, text := range texts {
		on, off := readingOf(text, true), readingOf(text, false)
		redacted[k] = redactReadings(text, on, off)
		for i, setting := range settings {
			ours[k][i] = off
			if setting == "on" {
				ours[k][i] = on
			}
			verdicts[k][i] = probe(text, ours[k][i], answered[i][k])
			if verdicts[k][i].conclusive {
				replaced[i] = append(replaced[i], replacedMarker(text))
				conclusive[i] = append(conclusive[i], k)
			}
		}
	}
	changed := askAll(t, conns, settings, replaced)
	for i := range settings {
		for j, k := range conclusive[i] {
			verdicts[k][i].token = !answered[i][k].agrees(changed[i][j], marker, markerReplacement)
		}
	}
	counts := newServerCounts()
	for k, entry := range entries {
		counts.count(entry, settings, ours[k], verdicts[k], redacted[k])
	}
	return counts
}

type serverCounts struct {
	asked, covered, inconclusive, named          int
	refusedByUs, refusalSpurious, refusalMissing int
	leaked, uncovered, shape, lost, ran          int
	ranTexts                                     map[string]bool
	refusals, leaks, losses                      firstLines
	tally                                        map[*scanlError]*classTally
}

func newServerCounts() *serverCounts {
	c := &serverCounts{
		ranTexts: map[string]bool{},
		refusals: firstLines{limit: 10},
		leaks:    firstLines{limit: 20},
		losses:   firstLines{limit: 20},
		tally:    map[*scanlError]*classTally{},
	}
	for i := range scanlErrors {
		c.tally[&scanlErrors[i]] = &classTally{}
	}
	return c
}

func (c *serverCounts) count(entry sampleText, settings [2]string, ours [2]reading, verdicts [2]verdict, redacted string) {
	text := entry.text
	printed := strings.Contains(redacted, marker)
	for i, setting := range settings {
		switch {
		case ours[i].failure >= 0 && !verdicts[i].failed:
			c.refusalSpurious++
			c.refusals.add(fmt.Sprintf("scs=%s %q: our reading is refused at %d, the server ran it", setting, text, ours[i].failure))
		case ours[i].failure < 0 && verdicts[i].lexical:
			c.refusalMissing++
			c.refusals.add(fmt.Sprintf("scs=%s %q: the server's lexer refused it, our reading did not", setting, text))
		}
		if ours[i].failure >= 0 {
			c.refusedByUs++
		}
		if !verdicts[i].failed {
			c.ran++
			c.ranTexts[text] = true
		}
		if class := verdicts[i].class; class != nil && (verdicts[i].lexical || class.shared) {
			hits := c.tally[class]
			if entry.class == nil {
				hits.generated++
			} else {
				hits.fixed++
				if class == entry.class {
					hits.raised = true
				}
			}
		}
		if entry.class != nil {
			hits := c.tally[entry.class]
			hits.saw = append(hits.saw, "scs="+setting+": "+raisedWhat(verdicts[i]))
		}
		switch {
		case verdicts[i].coversFrom >= 0:
			c.covered++
			if printed {
				c.uncovered++
				c.leaks.add(fmt.Sprintf("scs=%s %q -> %q: the server's own lexer refused it at byte %d, at or before the marker", setting, text, redacted, verdicts[i].coversFrom))
			}
		case verdicts[i].name:
			c.named++
		case !verdicts[i].conclusive:
			c.inconclusive++
		default:
			c.asked++
		}
		if verdicts[i].conclusive && !verdicts[i].name && !verdicts[i].token && printed {
			c.leaked++
			c.leaks.add(fmt.Sprintf("scs=%s %q -> %q: the server answered the same with %s in its place", setting, text, redacted, markerReplacement))
		}
	}
	if verdicts[0].conclusive && verdicts[1].conclusive && verdicts[0].token && verdicts[1].token &&
		!verdicts[0].name && !verdicts[1].name {
		c.shape++
		if !printed {
			c.lost++
			c.losses.add(fmt.Sprintf("%q -> %q: the server read the marker as a token of its own under both settings", text, redacted))
		}
	}
}

func (c *serverCounts) add(chunk *serverCounts) {
	c.asked += chunk.asked
	c.covered += chunk.covered
	c.inconclusive += chunk.inconclusive
	c.named += chunk.named
	c.refusedByUs += chunk.refusedByUs
	c.refusalSpurious += chunk.refusalSpurious
	c.refusalMissing += chunk.refusalMissing
	c.leaked += chunk.leaked
	c.uncovered += chunk.uncovered
	c.shape += chunk.shape
	c.lost += chunk.lost
	c.ran += chunk.ran
	for text := range chunk.ranTexts {
		c.ranTexts[text] = true
	}
	c.refusals.addAll(chunk.refusals)
	c.leaks.addAll(chunk.leaks)
	c.losses.addAll(chunk.losses)
	for class, hits := range chunk.tally {
		sum := c.tally[class]
		sum.generated += hits.generated
		sum.fixed += hits.fixed
		sum.raised = sum.raised || hits.raised
		sum.saw = append(sum.saw, hits.saw...)
	}
}

type firstLines struct {
	limit int
	lines []string
}

func (f *firstLines) add(line string) {
	if len(f.lines) < f.limit && !slices.Contains(f.lines, line) {
		f.lines = append(f.lines, line)
	}
}

func (f *firstLines) addAll(other firstLines) {
	for _, line := range other.lines {
		f.add(line)
	}
}
