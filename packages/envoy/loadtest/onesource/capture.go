package onesource

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
)

// Tap stands between one server and its database and keeps, in memory alone, each statement that
// the server sends with its values. Replayed with explain, a statement gives the plan that its own
// text and values have: pg_stat_statements keeps neither, so a partial index would not fit its text.
type Tap struct {
	database *pgx.ConnConfig
	listener net.Listener

	edits []Edit

	mu     sync.Mutex
	edited int
	on     bool
	sent   []Sent
	texts  map[string]bool
	lines  map[int]*line
	answer chan struct{}
	held   time.Duration
	next   int
}

// Edit changes a statement on its way to the database.
type Edit struct{ Find, Put string }

// NoWarmUp makes the query with which a server picks the comment lists to keep in its memory from
// its start give no list. Else a list that the server has read by itself costs a request nothing,
// and its statements come at any time of the first half a minute.
var NoWarmUp = Edit{Find: "counted.comments >= $2", Put: "counted.comments >= $2 and false"}

// Sent is one statement that a server sent. It is never printed.
type Sent struct {
	line    int
	turn    int
	text    string
	values  [][]byte
	types   []uint32
	formats []int16
}

type line struct {
	settings map[string]string
	session  []Sent
	prepared map[string]*prepared
	asked    []*prepared
	inside   bool
	turn     int
}

type prepared struct {
	text  string
	types []uint32
}

var (
	begins     = regexp.MustCompile(`(?is)\A\s*(?:begin|start\s+transaction)\b`)
	ends       = regexp.MustCompile(`(?is)\A\s*(?:commit|end|rollback|abort)\b(?:\s+(?:work|transaction))?\s*;?\s*\z`)
	settings   = regexp.MustCompile(`(?is)\A\s*(?:set|reset)\s|\A\s*select\s+(?:pg_catalog\.)?set_config\s*\(`)
	commits    = regexp.MustCompile(`(?i)\A\s*(?:commit|end)(?:\s|;|\z)`)
	leading    = regexp.MustCompile(`(?s)\A(?:\s|--[^\n]*\n|/\*.*?\*/)*`)
	constants  = regexp.MustCompile(`(?i)(?:-\s*)?(?:'(?:[^']|'')*'|\$\d+(?: /\*, \.\.\. \*/)?|\b(?:\d+(?:\.\d+)?(?:e[-+]?\d+)?|true|false|null)\b)`)
	lists      = regexp.MustCompile(`\?(?:\s*,\s*\?)+`)
	marks      = regexp.MustCompile(`(?is)\A\s*(?:savepoint|release|rollback\s+to)\b`)
	setsByCall = regexp.MustCompile(`(?is)\A\s*select\s+(?:pg_catalog\.)?set_config\s*\(`)
	shared     = regexp.MustCompile(`(?is)\A\s*(?:set\s+transaction\b|select\s+(?:pg_catalog\.)?pg_export_snapshot\s*\()`)
	forNow     = regexp.MustCompile(`(?is)\A\s*set\s+local\b`)
	forGood    = regexp.MustCompile(`(?is),\s*false\s*\)`)
	planned    = regexp.MustCompile(`(?is)\A(?:\s|--[^\n]*\n|/\*.*?\*/)*(?:select|with|insert|update|delete|merge|values)\b`)
)

// OpenTap listens on this machine for a server and passes what it sends to the database.
func OpenTap(ctx context.Context, database *pgx.ConnConfig, edits ...Edit) (*Tap, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, Fail("opening the tap", err)
	}
	tap := &Tap{database: database.Copy(), listener: listener, lines: map[int]*line{}, edits: edits, held: heldFor}
	go tap.accept()
	return tap, nil
}

// Close ends the tap. The connections through it end with the server.
func (t *Tap) Close() { _ = t.listener.Close() }

// Edited is the number of statements that the tap has changed.
func (t *Tap) Edited() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.edited
}

func (t *Tap) edit(kind byte, body []byte) []byte {
	if kind != 'P' && kind != 'Q' {
		return body
	}
	for _, edit := range t.edits {
		if changed := bytes.Replace(body, []byte(edit.Find), []byte(edit.Put), 1); len(changed) != len(body) {
			t.mu.Lock()
			t.edited++
			t.mu.Unlock()
			body = changed
		}
	}
	return body
}

// DSN is the database's address through the tap. A server that connects through it does not wait for the disk
// at a commit, so the time of a write holds its work and its triggers, and not how busy the disk was.
func (t *Tap) DSN() string {
	at := url.URL{
		Scheme: "postgres", Host: t.listener.Addr().String(), Path: "/" + t.database.Database,
		User: url.UserPassword(t.database.User, t.database.Password), RawQuery: "sslmode=disable&synchronous_commit=off",
	}
	return at.String()
}

// During gives what the server sent while do ran.
func (t *Tap) During(do func()) []Sent {
	t.mu.Lock()
	t.on, t.sent = true, nil
	t.mu.Unlock()
	do()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.on = false
	return t.sent
}

const heldFor = 50 * time.Millisecond

// Needed is During for one request, and gives only what its answer needed. Each statement waits on its
// way for a moment. Where the answer comes meanwhile, it did not need that statement: the server does
// that work after it. A statement that the answer needs keeps the answer back.
func (t *Tap) Needed(request func()) []Sent {
	answer := make(chan struct{})
	t.mu.Lock()
	t.answer = answer
	t.mu.Unlock()
	sent := t.During(request)
	close(answer)
	return sent
}

func (t *Tap) hold() {
	t.mu.Lock()
	answer, held := t.answer, t.held
	t.mu.Unlock()
	if answer == nil {
		return
	}
	select {
	case <-answer:
	case <-time.After(held):
	}
}

func (t *Tap) accept() {
	for {
		server, err := t.listener.Accept()
		if err != nil {
			return
		}
		go t.serve(server)
	}
}

func (t *Tap) serve(server net.Conn) {
	defer func() { _ = server.Close() }()
	first, startup, cancel, err := readStartup(server)
	if err != nil {
		return
	}
	database, err := t.dial()
	if err != nil {
		return
	}
	defer func() { _ = database.Close() }()
	if _, err := database.Write(first); err != nil || cancel {
		return
	}
	t.mu.Lock()
	t.next++
	id := t.next
	own := &line{settings: startup, prepared: map[string]*prepared{}}
	t.lines[id] = own
	t.mu.Unlock()

	done := make(chan struct{}, 2)
	go func() {
		_ = pass(database, server, func(kind byte, body []byte) []byte {
			body = t.edit(kind, body)
			t.fromServer(id, own, kind, body)
			return body
		})
		done <- struct{}{}
	}()
	go func() {
		_ = pass(server, database, func(kind byte, body []byte) []byte {
			t.fromDatabase(own, kind, body)
			return body
		})
		done <- struct{}{}
	}()
	<-done
}

func (t *Tap) dial() (net.Conn, error) {
	conn, err := net.Dial("tcp", net.JoinHostPort(t.database.Host, strconv.Itoa(int(t.database.Port))))
	if err != nil || t.database.TLSConfig == nil {
		return conn, err
	}
	return startTLS(conn, t.database.TLSConfig)
}

const (
	sslRequest    = 80877103
	gssRequest    = 80877104
	cancelRequest = 80877102
	startupLimit  = 1 << 16
	messageHead   = 5
)

func readStartup(conn net.Conn) (raw []byte, settings map[string]string, cancel bool, err error) {
	for {
		head := make([]byte, 8)
		if _, err := io.ReadFull(conn, head); err != nil {
			return nil, nil, false, err
		}
		size, code := binary.BigEndian.Uint32(head), binary.BigEndian.Uint32(head[4:])
		if code == sslRequest || code == gssRequest {
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return nil, nil, false, err
			}
			continue
		}
		if size < uint32(len(head)) || size > startupLimit {
			return nil, nil, false, errors.New("a startup message of a wrong size")
		}
		body := make([]byte, size-uint32(len(head)))
		if _, err := io.ReadFull(conn, body); err != nil {
			return nil, nil, false, err
		}
		raw = append(head, body...)
		if code == cancelRequest {
			return raw, nil, true, nil
		}
		var message pgproto3.StartupMessage
		if err := message.Decode(raw[4:]); err != nil {
			return nil, nil, false, err
		}
		return raw, message.Parameters, false, nil
	}
}

func pass(to io.Writer, from io.Reader, look func(kind byte, body []byte) []byte) error {
	in, out := bufio.NewReaderSize(from, 1<<16), bufio.NewWriterSize(to, 1<<16)
	head := make([]byte, messageHead)
	for {
		if _, err := io.ReadFull(in, head); err != nil {
			return err
		}
		size := int(binary.BigEndian.Uint32(head[1:])) - 4
		if size < 0 {
			return errors.New("a message of a wrong size")
		}
		if watched(head[0]) {
			body := make([]byte, size)
			if _, err := io.ReadFull(in, body); err != nil {
				return err
			}
			body = look(head[0], body)
			binary.BigEndian.PutUint32(head[1:], uint32(len(body)+4))
			if _, err := out.Write(append(slices.Clone(head), body...)); err != nil {
				return err
			}
		} else if _, err := out.Write(head); err != nil {
			return err
		} else if _, err := io.CopyN(out, in, int64(size)); err != nil {
			return err
		}
		if in.Buffered() == 0 {
			if err := out.Flush(); err != nil {
				return err
			}
		}
	}
}

func watched(kind byte) bool {
	return slices.Contains([]byte{'P', 'B', 'Q', 'D', 'C', 't', 'Z'}, kind)
}

func (t *Tap) fromServer(id int, own *line, kind byte, body []byte) {
	if kind == 'Q' || kind == 'B' {
		t.hold()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch kind {
	case 'P':
		var parse pgproto3.Parse
		if parse.Decode(body) == nil {
			own.prepared[parse.Name] = &prepared{text: parse.Query, types: slices.Clone(parse.ParameterOIDs)}
		}
	case 'D':
		var describe pgproto3.Describe
		if describe.Decode(body) == nil && describe.ObjectType == 'S' {
			own.asked = append(own.asked, own.prepared[describe.Name])
		}
	case 'C':
		var gone pgproto3.Close
		if gone.Decode(body) == nil && gone.ObjectType == 'S' {
			delete(own.prepared, gone.Name)
		}
	case 'Q':
		var query pgproto3.Query
		if query.Decode(body) == nil {
			t.keep(own, Sent{line: id, text: query.String})
		}
	case 'B':
		var bind pgproto3.Bind
		if bind.Decode(body) != nil {
			return
		}
		statement := own.prepared[bind.PreparedStatement]
		if statement == nil {
			return
		}
		sent := Sent{line: id, text: statement.text, types: statement.types, formats: slices.Clone(bind.ParameterFormatCodes)}
		for _, value := range bind.Parameters {
			sent.values = append(sent.values, slices.Clone(value))
		}
		t.keep(own, sent)
	}
}

const noTransaction = 'I'

func (t *Tap) fromDatabase(own *line, kind byte, body []byte) {
	if kind != 't' && kind != 'Z' {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind == 'Z' {
		if len(body) == 1 && body[0] == noTransaction {
			own.inside = false
			own.turn++
		}
		return
	}
	if len(own.asked) == 0 {
		return
	}
	statement := own.asked[0]
	own.asked = own.asked[1:]
	var described pgproto3.ParameterDescription
	if statement != nil && described.Decode(body) == nil {
		statement.types = slices.Clone(described.ParameterOIDs)
	}
}

func (t *Tap) keep(own *line, sent Sent) {
	switch {
	case begins.MatchString(sent.text):
		own.inside = true
	case ends.MatchString(sent.text):
		own.inside = false
	case settings.MatchString(sent.text) && !own.inside && lasts(sent.text):
		own.session = append(own.session, sent)
	}
	if !t.texts[sent.text] {
		if t.texts == nil {
			t.texts = map[string]bool{}
		}
		t.texts[sent.text], t.texts[withoutValues(sent.text)] = true, true
	}
	sent.turn = own.turn
	if t.on {
		t.sent = append(t.sent, sent)
	}
}

func withoutValues(text string) string {
	text = strings.TrimRight(text[len(leading.FindString(text)):], "; \t\r\n")
	return lists.ReplaceAllString(constants.ReplaceAllString(text, "?"), "?")
}

func (t *Tap) sends(counted string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.texts[withoutValues(counted)]
}

func lasts(setting string) bool {
	if setsByCall.MatchString(setting) {
		return forGood.MatchString(setting)
	}
	return !forNow.MatchString(setting) && !shared.MatchString(setting)
}

// Explained is one statement of a request with its plan.
type Explained struct {
	Plan  Plan
	Write bool
	text  string
}

// Explain runs what a server sent once more and gives the plans.
func (t *Tap) Explain(ctx context.Context, sent []Sent) ([]Explained, error) {
	replay, err := t.Replay(ctx, sent)
	if err != nil {
		return nil, err
	}
	defer replay.Close(ctx)
	return replay.Run(ctx, true)
}

// Replay runs what a server sent again and again, each on a connection with the role and the
// settings of the server's own. It keeps the statements prepared, as the server does: after five
// runs PostgreSQL may take one plan for every value, and the largest items feel that most.
type Replay struct {
	lines []*replayed
}

type replayed struct {
	conn  *pgconn.PgConn
	sent  []Sent
	ready []string
	first []string
}

// Replay prepares to run the statements again.
func (t *Tap) Replay(ctx context.Context, sent []Sent) (*Replay, error) {
	replay := &Replay{}
	for _, id := range linesOf(sent) {
		conn, err := t.likeServer(ctx, id)
		if err != nil {
			replay.Close(ctx)
			return nil, err
		}
		mine := slices.DeleteFunc(slices.Clone(sent), func(s Sent) bool { return s.line != id })
		replay.lines = append(replay.lines, &replayed{conn: conn, sent: mine, ready: make([]string, len(mine))})
		for _, own := range []string{`set statement_timeout = 0`, `set default_transaction_read_only = on`} {
			if _, err := conn.Exec(ctx, own).ReadAll(); err != nil {
				replay.Close(ctx)
				return nil, Fail("a setting for a plan", err)
			}
		}
	}
	return replay, nil
}

// With begins each transaction with these statements, and the rollback at its end takes them back.
func (r *Replay) With(first []string) {
	for _, line := range r.lines {
		line.first = first
	}
}

// Close ends the connections.
func (r *Replay) Close(ctx context.Context) {
	for _, line := range r.lines {
		_ = line.conn.Close(ctx)
	}
}

// Run runs each read with explain (analyze, buffers) and each write with explain alone, and ends
// each transaction with a rollback. Without reading, every statement is only planned.
func (r *Replay) Run(ctx context.Context, reading bool) ([]Explained, error) {
	var out []Explained
	for _, line := range r.lines {
		plans, err := line.run(ctx, reading)
		if err != nil {
			return nil, err
		}
		out = append(out, plans...)
	}
	return out, nil
}

func linesOf(sent []Sent) (ids []int) {
	for _, s := range sent {
		if !slices.Contains(ids, s.line) {
			ids = append(ids, s.line)
		}
	}
	return ids
}

func (t *Tap) likeServer(ctx context.Context, id int) (*pgconn.PgConn, error) {
	t.mu.Lock()
	own := t.lines[id]
	session := slices.Clone(own.session)
	t.mu.Unlock()
	config := t.database.Config.Copy()
	for name, value := range own.settings {
		if name != "user" && name != "database" && name != "application_name" {
			config.RuntimeParams[name] = value
		}
	}
	conn, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		return nil, Fail("connecting for a plan", err)
	}
	for _, setting := range session {
		if err := send(ctx, conn, setting.text, setting); err != nil {
			return nil, errors.Join(Fail("a setting of the server's session", err), conn.Close(ctx))
		}
	}
	return conn, nil
}

func (l *replayed) run(ctx context.Context, reading bool) ([]Explained, error) {
	var out []Explained
	inside := false
	open := func() error {
		if inside {
			return nil
		}
		inside = true
		begin := `begin read only`
		if len(l.first) > 0 {
			begin = `begin read write; ` + strings.Join(l.first, "; ") + `; set transaction read only`
		}
		_, err := l.conn.Exec(ctx, begin).ReadAll()
		return err
	}
	shut := func() error {
		if !inside {
			return nil
		}
		inside = false
		_, err := l.conn.Exec(ctx, `rollback`).ReadAll()
		return err
	}
	turn := -1
	for i, statement := range l.sent {
		var err error
		if statement.turn != turn {
			turn, err = statement.turn, shut()
		}
		text := statement.text
		switch {
		case err != nil:
		case begins.MatchString(text):
			if err = open(); err == nil {
				err = l.settle(ctx, text)
			}
		case ends.MatchString(text):
			err = shut()
		case marks.MatchString(text), shared.MatchString(text), settings.MatchString(text) && lasts(text):
		case settings.MatchString(text):
			if err = open(); err == nil {
				err = l.set(ctx, statement)
			}
		case planned.MatchString(text):
			if err = open(); err != nil {
				break
			}
			var one Explained
			if one, err = l.explain(ctx, i, reading); err == nil {
				one.text = text
				out = append(out, one)
			}
		}
		if err != nil {
			return nil, Fail("a plan of a server's statement", errors.Join(err, shut()))
		}
	}
	return out, Closing(shut())
}

// Closing names a transaction that could not end.
func Closing(err error) error {
	if err == nil {
		return nil
	}
	return Fail("the end of a plan's transaction", err)
}

func (l *replayed) settle(ctx context.Context, begin string) error {
	_, rest, more := strings.Cut(begin, ";")
	for more {
		var one string
		one, rest, more = strings.Cut(rest, ";")
		switch {
		case strings.TrimSpace(one) == "" || shared.MatchString(one):
		case !settings.MatchString(one):
			return Refuse("a begin holds more than settings")
		default:
			if err := l.set(ctx, Sent{text: one}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *replayed) set(ctx context.Context, setting Sent) error {
	if err := send(ctx, l.conn, setting.text, setting); err != nil {
		return err
	}
	_, err := l.conn.Exec(ctx, `set local statement_timeout = 0`).ReadAll()
	return err
}

const readOnlyRefusal = "25006"

func (l *replayed) explain(ctx context.Context, i int, reading bool) (Explained, error) {
	if l.ready[i] == "" {
		var err error
		if l.ready[i], err = prepare(ctx, l.conn, fmt.Sprintf("replayed_%d", i), l.sent[i]); err != nil {
			return Explained{}, err
		}
	}
	const alone = `explain (verbose, format json) `
	if !reading {
		raw, err := planOf(ctx, l.conn, alone+l.ready[i])
		if err != nil {
			return Explained{}, err
		}
		plan, err := ReadPlan(raw)
		return Explained{Plan: plan}, err
	}
	if _, err := l.conn.Exec(ctx, `savepoint before_plan`).ReadAll(); err != nil {
		return Explained{}, err
	}
	raw, err := planOf(ctx, l.conn, `explain (analyze, buffers, verbose, timing off, serialize text, format json) `+l.ready[i])
	write := false
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == readOnlyRefusal {
		write = true
		if _, err := l.conn.Exec(ctx, `rollback to before_plan`).ReadAll(); err != nil {
			return Explained{}, err
		}
		raw, err = planOf(ctx, l.conn, alone+l.ready[i])
	}
	if err != nil {
		return Explained{}, err
	}
	plan, err := ReadPlan(raw)
	return Explained{Plan: plan, Write: write}, err
}

func prepare(ctx context.Context, conn *pgconn.PgConn, name string, statement Sent) (string, error) {
	described, err := conn.Prepare(ctx, name, statement.text, statement.types)
	if err != nil {
		return "", err
	}
	if len(described.ParamOIDs) != len(statement.values) {
		return "", Refuse("a captured statement has another number of values than it takes")
	}
	if len(statement.values) == 0 {
		return `execute ` + name, nil
	}
	texts := make([]string, len(statement.values))
	for i := range texts {
		texts[i] = fmt.Sprintf(`$%d::text`, i+1)
	}
	written := conn.ExecParams(ctx, `select `+strings.Join(texts, `, `), statement.values, described.ParamOIDs, statement.formats, nil).Read()
	if written.Err != nil {
		return "", written.Err
	}
	for i, value := range written.Rows[0] {
		texts[i] = `null`
		if value != nil {
			texts[i] = ` E'` + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(string(value)) + `'`
		}
	}
	return `execute ` + name + `(` + strings.Join(texts, `, `) + `)`, nil
}

func planOf(ctx context.Context, conn *pgconn.PgConn, text string) ([]byte, error) {
	result := conn.ExecParams(ctx, text, nil, nil, nil, nil).Read()
	if result.Err != nil {
		return nil, result.Err
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		return nil, Refuse("explain gave no single row")
	}
	return result.Rows[0][0], nil
}

// Direct runs a statement of the program's own as the server would: with the login, the role and
// the settings of the connection on which the server sent another one.
type Direct struct {
	conn  *pgconn.PgConn
	line  int
	ready map[string]string
}

// Direct connects as the server did for a statement that it sent.
func (t *Tap) Direct(ctx context.Context, like Sent) (*Direct, error) {
	conn, err := t.likeServer(ctx, like.line)
	return &Direct{conn: conn, line: like.line, ready: map[string]string{}}, err
}

// Sent is the statement as the server would send it.
func (d *Direct) Sent(text string, values ...string) Sent {
	sent := Sent{line: d.line, text: text}
	for _, value := range values {
		sent.values = append(sent.values, []byte(value))
	}
	return sent
}

const ownList = "own_list"

// Ask runs the statement, kept prepared, and gives its number of rows.
func (d *Direct) Ask(ctx context.Context, sent Sent) (rows int64, took time.Duration, err error) {
	_, rows, took, err = d.First(ctx, sent)
	return rows, took, err
}

// First is Ask with the first value of the first row.
func (d *Direct) First(ctx context.Context, sent Sent) (value string, rows int64, took time.Duration, err error) {
	name, known := d.ready[sent.text]
	if !known {
		name = fmt.Sprint(ownList, "_", len(d.ready))
		if _, err := d.conn.Prepare(ctx, name, sent.text, sent.types); err != nil {
			return "", 0, 0, err
		}
		d.ready[sent.text] = name
	}
	began := time.Now()
	result := d.conn.ExecPrepared(ctx, name, sent.values, sent.formats, nil).Read()
	took = time.Since(began)
	if len(result.Rows) > 0 && len(result.Rows[0]) > 0 {
		value = string(result.Rows[0][0])
	}
	return value, int64(len(result.Rows)), took, result.Err
}

func (s Sent) names(id string) bool {
	return slices.ContainsFunc(s.values, func(value []byte) bool { return isID(value, id) })
}

func (s Sent) ofOneRun() bool {
	for i, value := range s.values {
		if i < len(s.types) && s.types[i] == pgtype.UUIDOID || len(value) == len(uuid.Nil.String()) && uuid.Validate(string(value)) == nil {
			return true
		}
	}
	return false
}

func isID(value []byte, id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && (string(value) == id || bytes.Equal(value, parsed[:]))
}

func (s Sent) instead(was, id string) Sent {
	s.values = slices.Clone(s.values)
	for i, value := range s.values {
		if !isID(value, was) {
			continue
		}
		if s.values[i] = []byte(id); len(value) == len(uuid.UUID{}) {
			parsed := uuid.MustParse(id)
			s.values[i] = parsed[:]
		}
	}
	return s
}

// Close ends the connection.
func (d *Direct) Close(ctx context.Context) {
	if d != nil {
		_ = d.conn.Close(ctx)
	}
}

func send(ctx context.Context, conn *pgconn.PgConn, text string, statement Sent) error {
	if len(statement.values) == 0 {
		_, err := conn.Exec(ctx, text).ReadAll()
		return err
	}
	return conn.ExecParams(ctx, text, statement.values, statement.types, statement.formats, nil).Read().Err
}
