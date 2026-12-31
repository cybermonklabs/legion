package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

type asideFromRequestKey struct{}

const requestWritesKey = "dispatch.request_writes"

type requestWrites struct {
	aside bool
	wrote bool
}

func requestWritesOf(conn *pgx.Conn) *requestWrites {
	held := conn.PgConn().CustomData()
	writes, _ := held[requestWritesKey].(*requestWrites)
	if writes == nil {
		writes = &requestWrites{}
		held[requestWritesKey] = writes
	}
	return writes
}

func (s *timedSpan) aside() bool { return s.Value(asideFromRequestKey{}) != nil }

func (s *timedSpan) noteStatement(conn *pgx.Conn, sql string) {
	if conn != nil {
		s.noteIn(conn, sql, conn.PgConn().TxStatus())
	}
}

func (s *timedSpan) noteBatch(conn *pgx.Conn, queued []*pgx.QueuedQuery) {
	if conn == nil {
		return
	}
	status := conn.PgConn().TxStatus()
	for _, query := range queued {
		status = s.noteIn(conn, query.SQL, status)
	}
}

func (s *timedSpan) noteIn(conn *pgx.Conn, sql string, status byte) (after byte) {
	switch {
	case status == 'E', startsWithWord(sql, "rollback"), startsWithWord(sql, "savepoint"), startsWithWord(sql, "release"):
	case startsWithWord(sql, "begin"):
		*requestWritesOf(conn) = requestWrites{aside: s.aside()}
		return 'T'
	case startsWithWord(sql, "commit"):
		if writes := requestWritesOf(conn); status == 'T' && writes.wrote && !writes.aside {
			s.noteCommit()
		}
		return 'I'
	default:
		if class := statementClasses.of(sql).class; class == Write || class == Copy {
			s.noteWrite(conn, status)
		}
	}
	return status
}

func (s *timedSpan) noteCopy(conn *pgx.Conn) {
	if conn != nil {
		s.noteWrite(conn, conn.PgConn().TxStatus())
	}
}

func (s *timedSpan) noteWrite(conn *pgx.Conn, status byte) {
	if status == 'T' {
		requestWritesOf(conn).wrote = true
	} else if !s.aside() {
		s.noteCommit()
	}
}

func (s *timedSpan) noteCommit() {
	if s.commits {
		return
	}
	if connwait.SharedOf(s) != nil {
		connwait.Unbound(s)
		return
	}
	s.commits = true
	s.timing.NoteCommit()
}

func endCommit(ctx context.Context, tag pgconn.CommandTag, err error) {
	span := timedSpanOf(ctx)
	if span == nil || !span.commits {
		return
	}
	if tag.String() == "ROLLBACK" || err != nil && !AnsweredCommit(tag) && CommitStoredNothing(err) {
		span.commits = false
		span.timing.TakeBackCommit()
	}
}

func startsWithWord(sql, word string) bool {
	sql = strings.TrimLeft(sql, " \t\r\n")
	if len(sql) < len(word) || !strings.EqualFold(sql[:len(word)], word) {
		return false
	}
	return len(sql) == len(word) || strings.IndexByte(" \t\r\n;", sql[len(word)]) >= 0
}
