// Package onesource holds what the two test programs of dispatch://INFRA-10253 share: what they may
// print of masked data, the lists and writes they measure, and the rules they judge by.
package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const heldBack = "(held back)"

// Word is a text of the program itself. A value of the database never becomes one.
type Word string

type failure struct {
	said  string
	cause error
}

func (f failure) Error() string { return f.said }

func (f failure) Unwrap() error { return f.cause }

// Refuse is a stop whose reason is the program's own text.
func Refuse(reason Word) error { return failure{said: string(reason)} }

// Status is an answer of the server with a status that the program did not want.
type Status int

func (s Status) Error() string { return fmt.Sprintf("HTTP %d", int(s)) }

var refusalCode = regexp.MustCompile(`\A[A-Z][A-Z0-9_]{1,63}\z`)

type refused struct {
	Status
	code string
}

func (r refused) Error() string {
	if !refusalCode.MatchString(r.code) {
		return r.Status.Error()
	}
	return r.Status.Error() + " " + r.code
}

func codeOf(body []byte) string {
	var said struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &said)
	return cmp.Or(said.Code, said.Error.Code)
}

// Fail is err at a step of the program, with a text that a log may hold: of a database error the
// SQLSTATE and the names that PostgreSQL gives, of a stop of the program its reason, and of any
// other error only its kind, since a message can quote a row.
func Fail(step Word, err error) error {
	return failure{said: string(step) + ": " + said(err), cause: err}
}

var catalogName = regexp.MustCompile(`\A[A-Za-z_][A-Za-z0-9_$.]{0,62}\z`)

func said(err error) string {
	if joined, is := err.(interface{ Unwrap() []error }); is {
		var all []string
		for _, one := range joined.Unwrap() {
			all = append(all, said(one))
		}
		return strings.Join(all, ", and ")
	}
	var own failure
	if errors.As(err, &own) {
		return own.said
	}
	var server *pgconn.PgError
	if errors.As(err, &server) {
		text := "database error (SQLSTATE " + server.Code + ")"
		for _, named := range []struct{ kind, name string }{{"table", server.TableName}, {"column", server.ColumnName}, {"constraint", server.ConstraintName}} {
			if catalogName.MatchString(named.name) {
				text += ", " + named.kind + " " + named.name
			}
		}
		return text
	}
	var status Status
	var refusal refused
	var exit *exec.ExitError
	var network net.Error
	switch {
	case errors.As(err, &refusal):
		return refusal.Error()
	case errors.As(err, &status):
		return status.Error()
	case errors.As(err, &exit):
		return fmt.Sprintf("a program ended with exit %d", exit.ExitCode())
	case errors.Is(err, context.DeadlineExceeded):
		return "it ran out of time"
	case errors.Is(err, context.Canceled):
		return "it was stopped"
	case errors.As(err, &network), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection failed"
	}
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	if _, is := err.(interface{ Unwrap() []error }); is {
		return said(err)
	}
	return fmt.Sprintf("an error of kind %T", err)
}

// Plan is what a log may hold of one statement's plan: the kinds of its nodes, the names of tables
// and indexes, rows and pages. A plan's conditions can quote a row, so no field takes one.
type Plan struct {
	Node
	ExecutionMs float64 `json:"execution_ms"`
	ReadMs      float64 `json:"read_ms"`
	Written     float64 `json:"written,omitempty"`
	QueryID     int64   `json:"query_id,omitempty"`
}

// Pages are those of the plan and of the answer.
func (p Plan) Pages() float64 { return p.Node.Pages() + p.Written }

// Node is one node of a Plan.
type Node struct {
	Kind     string  `json:"kind"`
	Join     string  `json:"join,omitempty"`
	Table    string  `json:"table,omitempty"`
	Index    string  `json:"index,omitempty"`
	Rows     float64 `json:"rows"`
	Loops    float64 `json:"loops"`
	Hit      float64 `json:"hit"`
	Read     float64 `json:"read"`
	Children []Node  `json:"children,omitempty"`
}

type explained struct {
	Plan          explainedNode `json:"Plan"`
	ExecutionTime float64       `json:"Execution Time"`
	QueryID       int64         `json:"Query Identifier"`
	Serialization explainedNode `json:"Serialization"`
}

type explainedNode struct {
	Kind     string          `json:"Node Type"`
	Join     string          `json:"Join Type"`
	Table    string          `json:"Relation Name"`
	Index    string          `json:"Index Name"`
	Rows     float64         `json:"Actual Rows"`
	Loops    float64         `json:"Actual Loops"`
	Hit      float64         `json:"Shared Hit Blocks"`
	Read     float64         `json:"Shared Read Blocks"`
	ReadMs   float64         `json:"Shared I/O Read Time"`
	Children []explainedNode `json:"Plans"`
}

// ReadPlan reads the answer of explain (format json).
func ReadPlan(raw []byte) (Plan, error) {
	var plans []explained
	if err := json.Unmarshal(raw, &plans); err != nil {
		return Plan{}, Refuse("a plan is not the JSON of explain")
	}
	if len(plans) != 1 {
		return Plan{}, Refuse("explain gave no single plan")
	}
	one := plans[0]
	return Plan{
		Node: one.Plan.node(), ExecutionMs: one.ExecutionTime, ReadMs: one.Plan.ReadMs + one.Serialization.ReadMs,
		Written: one.Serialization.Hit + one.Serialization.Read, QueryID: one.QueryID,
	}, nil
}

func (n explainedNode) node() Node {
	out := Node{Kind: n.Kind, Join: n.Join, Table: n.Table, Index: n.Index, Rows: n.Rows, Loops: n.Loops, Hit: n.Hit, Read: n.Read}
	for _, child := range n.Children {
		out.Children = append(out.Children, child.node())
	}
	return out
}

// Pages are the pages that the node and those under it read, from memory or not.
func (n Node) Pages() float64 { return n.Hit + n.Read }

// Shape is the node's outline without its numbers: two plans of one shape are the same plan.
func (n Node) Shape() string {
	var out strings.Builder
	out.WriteString(n.Kind)
	for _, part := range []string{n.Join, n.Table, n.Index} {
		if part != "" {
			out.WriteString(" " + part)
		}
	}
	if len(n.Children) == 0 {
		return out.String()
	}
	children := make([]string, len(n.Children))
	for i, child := range n.Children {
		children[i] = child.Shape()
	}
	return out.String() + "(" + strings.Join(children, ", ") + ")"
}

// Uses says whether the index stands in the node or under it.
func (n Node) Uses(index string) bool {
	if n.Index == index {
		return true
	}
	for _, child := range n.Children {
		if child.Uses(index) {
			return true
		}
	}
	return false
}

// Field is one value of a line of the log.
type Field struct {
	key   Word
	value any
}

// Name is a name that the program or the catalog of the database gives: a route, a list, an index.
func Name(key, name Word) Field { return Field{key, string(name)} }

var printedID = regexp.MustCompile(`\A(?:[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|[A-Z][A-Z0-9]{1,15}(?:-[1-9][0-9]{0,8})?|[0-9a-f]{40}|-?[0-9]{1,19})\z`)

// ID is an id of a row or the key of a project or an issue. A value of another form is held back.
func ID(key Word, id string) Field {
	if !printedID.MatchString(id) {
		id = heldBack
	}
	return Field{key, id}
}

var printedPlace = regexp.MustCompile(`\A(all|[0-9]{1,6} of [0-9]{1,6} seen nowhere else|(?:open issue )?#[0-9]{1,6})(?: (\S+))?\z`)

// Placed is the name of an item: its place in the order by size, with the id behind it. An id of
// another form is held back.
func Placed(key Word, name string) Field {
	parts := printedPlace.FindStringSubmatch(name)
	switch {
	case parts == nil:
		return ID(key, name)
	case parts[2] != "" && !printedID.MatchString(parts[2]):
		name = parts[1] + " " + heldBack
	}
	return Field{key, name}
}

// Count is a number of rows, pages or requests.
func Count[N ~int | ~int64 | ~float64](key Word, n N) Field { return Field{key, n} }

// Millis is a time that something took, in milliseconds.
func Millis(key Word, d time.Duration) Field {
	return Field{key, float64(d.Microseconds()) / 1000}
}

// At is a moment, in UTC.
func At(key Word, at time.Time) Field { return Field{key, at.UTC().Format(time.RFC3339)} }

// Yes is a yes or a no.
func Yes(key Word, yes bool) Field { return Field{key, yes} }

// Outline is a plan with its numbers.
func Outline(key Word, plan Plan) Field { return Field{key, plan} }

// Failure is what stopped a step.
func Failure(key Word, err error) Field { return Field{key, said(err)} }

// State is where a half of the lists' run stands.
type State string

// The states that the program that makes and deletes the clones reads.
const (
	Started State = "started"
	Ended   State = "ended"
	Failed  State = "failed"
)

// Log is the one way by which the two programs write.
type Log struct {
	mu  sync.Mutex
	w   io.Writer
	now func() time.Time
	err error
}

// NewLog writes to w and reads the time from now.
func NewLog(w io.Writer, now func() time.Time) *Log { return &Log{w: w, now: now} }

// Say writes one line of JSON.
func (l *Log) Say(what Word, fields ...Field) {
	var line strings.Builder
	line.WriteString(`{"at":` + quoted(l.now().UTC().Format(time.RFC3339)) + `,"what":` + quoted(string(what)))
	for _, field := range fields {
		value, err := json.Marshal(field.value)
		if err != nil {
			value = []byte(quoted(heldBack))
		}
		line.WriteString("," + quoted(string(field.key)) + ":" + string(value))
	}
	line.WriteString("}\n")
	l.mu.Lock()
	defer l.mu.Unlock()
	l.write(line.String())
}

// Step writes the line by which the Job that makes the clones follows a half. Behind state=ended and
// state=failed that Job takes exit= and then seconds=, each of which may be missing, and it refuses a
// line with anything else there. This one has neither: both stand in the line of the log before it.
func (l *Log) Step(run Word, state State, took time.Duration, exit int) {
	if state != Started {
		l.Say("a half comes to its last line", Name("run", run), Name("state", Word(state)), Count("exit", exit), Count("seconds", int64(took.Round(time.Second)/time.Second)))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.write(fmt.Sprintf("loadtest-step/1 run=%s step=lists state=%s\n", run, state))
}

func (l *Log) write(line string) {
	_, err := io.WriteString(l.w, line)
	l.err = errors.Join(l.err, err)
}

// Whole gives err, or where a line of the log was not written that failure: nobody can read such a result.
func (l *Log) Whole(err error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return Fail("writing the log", l.err)
	}
	return err
}

func quoted(text string) string {
	raw, _ := json.Marshal(text)
	return string(raw)
}
