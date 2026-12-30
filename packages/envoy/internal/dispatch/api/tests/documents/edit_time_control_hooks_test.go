//go:build !race && testhooks

package documents_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	controlSeries = 60
	controlPause  = 250 * time.Millisecond
	controlMargin = 10 * time.Millisecond
)

// editControl is a commit that no edit has a part in, of as many bytes as one edit writes to the
// database's log. One runs right before and right after each timed edit. If either takes longer than
// limit, the disk had other work, and the edit counts neither as a pass nor as a miss.
type editControl struct {
	body  []byte
	limit time.Duration
}

type controlSession struct {
	conn *pgx.Conn
	body []byte
}

func (c editControl) session(t *testing.T, database *store.Store) controlSession {
	t.Helper()
	conn, err := database.Pool.Dedicated(context.Background(), "edit-time-control")
	if err != nil {
		t.Fatalf("connect the control write: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, statement := range []string{
		"create table edit_time_control (body bytea not null)",
		"alter table edit_time_control alter column body set storage external",
	} {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the table of the control write: %v", err)
		}
	}
	session := controlSession{conn: conn, body: c.body}
	session.write(t)
	// The copy that the rig made of the shape's database is still on its way to the disk, and the first edit would wait for it.
	if _, err := conn.Exec(context.Background(), "checkpoint"); err != nil {
		t.Fatalf("write out what the rig prepared: %v", err)
	}
	return session
}

func (s controlSession) write(t *testing.T) time.Duration {
	t.Helper()
	start := time.Now()
	if _, err := s.conn.Exec(context.Background(), "insert into edit_time_control (body) values ($1)", s.body); err != nil {
		t.Fatalf("the control write: %v", err)
	}
	return time.Since(start)
}

func (s controlSession) logPosition(t *testing.T) int {
	t.Helper()
	var position int
	if err := s.conn.QueryRow(context.Background(), "select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint").Scan(&position); err != nil {
		t.Fatalf("read the position of the database's log: %v", err)
	}
	return position
}

// newEditControl sizes the control write by the edits of shape, and takes its quiet time from the
// faster half of a series.
func newEditControl(t *testing.T, shape editShape) editControl {
	t.Helper()
	rig := newEditRig(t, storetest.OpenFilled(t, filledShape(t, shape)))
	warmUp(t, rig, rig.named(t, warmUpDocument))
	document := rig.named(t, measuredDocument)
	places := placesOf(t, rig.stored(t, document))
	session := editControl{body: []byte{}}.session(t, rig.database)
	written := make([]int, 0, editsInACell)
	for number := 1; number <= editsInACell; number++ {
		op, place, ok := places.operation(editChange, number)
		if !ok {
			break
		}
		request := editRequest{ops: []model.EditOp{op}, guard: rig.guard(t, document, place)}
		before := session.logPosition(t)
		rig.edit(t, document, request)
		written = append(written, session.logPosition(t)-before)
	}
	if len(written) == 0 {
		shape.lacks(t, "the shape %s has no paragraph whose edit gives the size of the control write", shape.name)
	}
	slices.Sort(written)
	session.body = make([]byte, written[len(written)/2])
	if _, err := rand.Read(session.body); err != nil {
		t.Fatalf("make the body of the control write: %v", err)
	}
	series := make([]time.Duration, 0, controlSeries)
	for range controlSeries {
		series = append(series, session.write(t))
		time.Sleep(controlPause)
	}
	slices.Sort(series)
	quiet := series[len(series)/4]
	control := editControl{body: session.body, limit: quiet + max(quiet, controlMargin)}
	fmt.Printf("CONTROL shape=%s bytes=%d writes=%d quiet=%.4f slowest=%.4f limit=%.4f: an edit counts when the control writes before and after it both end within the limit\n",
		shape.name, len(control.body), len(series), quiet.Seconds(), series[len(series)-1].Seconds(), control.limit.Seconds())
	return control
}

type controlledEdit struct {
	timedEdit
	before, after time.Duration
	logged        int
}

func (s controlSession) edit(t *testing.T, rig *editRig, document editedDocument, edit editRequest) controlledEdit {
	t.Helper()
	before, start := s.write(t), s.logPosition(t)
	timed := rig.edit(t, document, edit)
	logged := s.logPosition(t) - start
	return controlledEdit{timedEdit: timed, before: before, after: s.write(t), logged: logged}
}

func (c editControl) counts(edit controlledEdit) bool {
	return edit.before <= c.limit && edit.after <= c.limit
}
