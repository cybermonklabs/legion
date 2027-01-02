package store

import (
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	statementBytes = 160
	argumentLength = 8
)

type sendRoom int

func (sendRoom) Frontend() {}

func (sendRoom) Decode([]byte) error { return errors.ErrUnsupported }

func (r sendRoom) Encode(dst []byte) ([]byte, error) { return slices.Grow(dst, int(r)), nil }

type textWithRoom struct {
	text     string
	frontend *pgproto3.Frontend
	room     sendRoom
}

func (t textWithRoom) TextValue() (pgtype.Text, error) {
	t.frontend.Send(t.room)
	return pgtype.Text{String: t.text, Valid: true}, nil
}

func makeRoomForTexts(tx pgx.Tx, queued []*pgx.QueuedQuery) {
	if !slices.ContainsFunc(queued, func(query *pgx.QueuedQuery) bool { return slices.ContainsFunc(query.Arguments, isLargeText) }) {
		return
	}
	conn := pgxConnOf(tx)
	if conn == nil {
		return
	}
	frontend := conn.PgConn().Frontend()
	room := 0
	for _, query := range slices.Backward(queued) {
		room += statementBytes + argumentLength*len(query.Arguments) + argumentsBytes(query.Arguments)
		if !slices.ContainsFunc(query.Arguments, isLargeText) {
			continue
		}
		query.Arguments = slices.Clone(query.Arguments)
		for index, argument := range query.Arguments {
			if isLargeText(argument) {
				query.Arguments[index] = textWithRoom{text: argument.(string), frontend: frontend, room: sendRoom(room + room/32)}
			}
		}
	}
}

func isLargeText(argument any) bool {
	text, ok := argument.(string)
	return ok && len(text) > largeArgumentBytes
}
