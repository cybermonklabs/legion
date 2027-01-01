package keyset

import (
	"fmt"
	"strconv"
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

// ReadPlace reads the place that the database answered for the expression Order.Place.
func (o Order) ReadPlace(values []*string) (Place, error) {
	if len(values) != len(o.Columns) {
		return nil, fmt.Errorf("keyset: a place of %d values in the order %s, which has %d columns", len(values), o.Name, len(o.Columns))
	}
	place := make(Place, len(values))
	for index, value := range values {
		if value == nil {
			if o.Columns[index].Empty == EmptyNever {
				return nil, fmt.Errorf("keyset: a row without a value in column %d of the order %s, which says that each row has one", index+1, o.Name)
			}
			continue
		}
		switch o.Columns[index].Type {
		case Integer, Time:
			number, err := strconv.ParseInt(*value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("keyset: column %d of the order %s: %w", index+1, o.Name, err)
			}
			place[index] = IntegerValue(number)
		case UUID:
			id, err := uuid.Parse(*value)
			if err != nil {
				return nil, fmt.Errorf("keyset: column %d of the order %s: %w", index+1, o.Name, err)
			}
			place[index] = UUIDValue(id)
		default:
			place[index] = TextValue(*value)
		}
	}
	return place, nil
}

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
