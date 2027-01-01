package keyset

import (
	"time"

	"github.com/google/uuid"
)

// Place is where a row stands in an order: its value in each column.
type Place []Value

// Value is a row's value in one column. The zero Value stands for a row that has none there.
type Value struct {
	held   bool
	text   string
	number int64
}

// TextValue is a value of a Text column.
func TextValue(text string) Value { return Value{held: true, text: text} }

// IntegerValue is a value of an Integer column.
func IntegerValue(number int64) Value { return Value{held: true, number: number} }

// TimeValue is a value of a Time column, cut to the microsecond that the database keeps.
func TimeValue(at time.Time) Value { return Value{held: true, number: at.UnixMicro()} }

// UUIDValue is a value of a UUID column.
func UUIDValue(id uuid.UUID) Value { return Value{held: true, text: id.String()} }

// Arguments are the place's values as the parameters of Order.After.
func (o Order) Arguments(place Place) []any {
	arguments := make([]any, len(place))
	for index, value := range place {
		switch {
		case !value.held:
		case o.Columns[index].Type == Integer:
			arguments[index] = value.number
		case o.Columns[index].Type == Time:
			arguments[index] = time.UnixMicro(value.number).UTC()
		default:
			arguments[index] = value.text
		}
	}
	return arguments
}
