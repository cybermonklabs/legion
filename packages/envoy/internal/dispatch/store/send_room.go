package store

import (
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	statementBytes = 160
	argumentLength = 8
)

type sendRoom int

func (sendRoom) Frontend() {}

func (sendRoom) Decode([]byte) error { return errors.ErrUnsupported }

func (r sendRoom) Encode(dst []byte) ([]byte, error) {
	if cap(dst)-len(dst) >= int(r) {
		return dst, nil
	}
	return append(make([]byte, 0, len(dst)+int(r)), dst...), nil
}

type textWithRoom struct {
	text     string
	makeRoom func()
}

func (t textWithRoom) TextValue() (pgtype.Text, error) {
	t.makeRoom()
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
		needed := sendRoom(room + room/32)
		makeRoom := func() { frontend.Send(needed) }
		query.Arguments = slices.Clone(query.Arguments)
		for index, argument := range query.Arguments {
			if isLargeText(argument) {
				query.Arguments[index] = textWithRoom{text: argument.(string), makeRoom: makeRoom}
			}
		}
	}
}

func isLargeText(argument any) bool {
	text, ok := argument.(string)
	return ok && len(text) > largeArgumentBytes
}
