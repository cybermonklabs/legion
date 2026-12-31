package onesource

import (
	"context"
	"time"
)

// Pattern lets a test see which item each request of a list asks for.
var Pattern = pattern

// Lost gives the values that a change deletes from the rows and that the graph does not have.
func Lost(ctx context.Context, k *Keep, change func()) ([]Difference, error) {
	stored, err := k.stored(ctx)
	if err != nil {
		return nil, err
	}
	change()
	return k.deleted(ctx, stored)
}

// Printed is the name of a field in the log.
func Printed(m *Marks, path string) string { return string(m.printed(path)) }

// WrongOf gives what the check has to say about two sets of rows, its control included.
func WrongOf(k *Keep, first, second map[Word]*Saving) ([]Word, error) {
	v := &verdict{log: k.Log}
	k.judge(v, first, second)
	err := k.control(v, first, second)
	return v.wrong, err
}

// MarksOf gives the marks of a row, and none where it is no JSON.
func MarksOf(m *Marks, raw string) []mark {
	marks, _ := m.Fields([]byte(raw))
	return marks
}

// SharesIn gives the share of each pass in an hour, and the numbers that a limit judges beside it.
func SharesIn(b *Beside, uses map[string]Use, long time.Duration) (map[string]float64, []Number) {
	numbers, _, shares := b.numbers(nil, uses, long)
	return shares, numbers
}
