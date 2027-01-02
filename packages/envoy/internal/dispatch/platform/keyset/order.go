// Package keyset pages a list by the place of its last row. A list declares each order it can be read in
// (Order). The package writes that order's ORDER BY and the condition of the rows behind a place, carries
// the place from one page to the next in a token, and cuts the page. Nothing is stored between two pages.
//
// A token is not signed, and its holder can read its values: a changed one names another place of a list that
// its caller may read anyway. So an order holds only values that the caller who gets the token may see, and the
// list checks anew on each page which rows the caller may see.
//
// An order whose values never change for a row is fixed. In a fixed order, a row that matches from the
// first page to the last comes exactly once, whatever joins or leaves the list between two pages.
package keyset

import (
	"cmp"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Type is the type of a column's values.
type Type int

const (
	// Text is text compared by its bytes, in the database as the collation "C".
	Text Type = iota
	// Integer is a whole number of at most 64 bits.
	Integer
	// Time is a time of the database, to the microsecond.
	Time
	// UUID is a uuid.
	UUID
)

// Empty is where the rows stand that have no value in a column, whatever its direction. An order read
// backwards has them at the other end, unless they are always last.
type Empty int

const (
	// EmptyNever says that each row has a value.
	EmptyNever Empty = iota
	// EmptyFirst puts the rows without a value before all others.
	EmptyFirst
	// EmptyLast puts the rows without a value behind all others.
	EmptyLast
	// EmptyAlwaysLast puts the rows without a value behind all others, and keeps them there in the order read
	// backwards.
	EmptyAlwaysLast
)

// Column is one column of an order. SQL is its expression in the list's query, and stays empty in a list
// that Go sorts.
type Column struct {
	SQL        string
	Type       Type
	Descending bool
	Empty      Empty
}

// Order is an order a list can be read in. Its last columns make a row unique: its id, or the values that
// together stand for one.
type Order struct {
	Name    string
	Fixed   bool
	Columns []Column
}

// Check says why the package can't page a list in the order, or nil.
func (o Order) Check() error {
	if o.Name == "" || len(o.Columns) == 0 {
		return errors.New("keyset: an order has a name and at least one column")
	}
	if o.Columns[len(o.Columns)-1].Empty != EmptyNever {
		return fmt.Errorf("keyset: the last column of the order %s can be empty, so two rows can share a place", o.Name)
	}
	return nil
}

// Reversed is the order read backwards. Only the rows without a value in a column that is EmptyAlwaysLast stay
// behind all others.
func (o Order) Reversed() Order {
	columns := make([]Column, len(o.Columns))
	for index, column := range o.Columns {
		column.Descending = !column.Descending
		switch column.Empty {
		case EmptyFirst:
			column.Empty = EmptyLast
		case EmptyLast:
			column.Empty = EmptyFirst
		}
		columns[index] = column
	}
	return Order{Name: o.Name, Fixed: o.Fixed, Columns: columns}
}

func (c Column) expression() string {
	if c.Type == Text {
		return "(" + c.SQL + `) collate "C"`
	}
	return "(" + c.SQL + ")"
}

var casts = [...]string{Text: "text", Integer: "bigint", Time: "timestamptz", UUID: "uuid"}

func (c Column) parameter(number int) string {
	return "$" + strconv.Itoa(number) + "::" + casts[c.Type]
}

func (c Column) operator() string {
	if c.Descending {
		return "<"
	}
	return ">"
}

// Terms is the order's ORDER BY, without those words.
func (o Order) Terms() string {
	terms := make([]string, len(o.Columns))
	for index, column := range o.Columns {
		terms[index] = column.expression() + " asc"
		if column.Descending {
			terms[index] = column.expression() + " desc"
		}
		switch column.Empty {
		case EmptyFirst:
			terms[index] += " nulls first"
		case EmptyLast, EmptyAlwaysLast:
			terms[index] += " nulls last"
		}
	}
	return strings.Join(terms, ", ")
}

// Place is the expression of a row's place, a text[] that ReadPlace reads.
func (o Order) Place() string {
	values := make([]string, len(o.Columns))
	for index, column := range o.Columns {
		switch column.Type {
		case Time:
			values[index] = "(extract(epoch from (" + column.SQL + ")) * 1000000)::bigint::text"
		default:
			values[index] = "(" + column.SQL + ")::text"
		}
	}
	return "array[" + strings.Join(values, ", ") + "]"
}

// After is the condition of the rows behind a place. Its parameters are the place's Arguments, the first of
// them $first. The text is the same for every place.
func (o Order) After(first int) string { return after(o.Columns, first) }

func after(columns []Column, first int) string {
	run := 1
	for columns[0].Empty == EmptyNever && run < len(columns) &&
		columns[run].Empty == EmptyNever && columns[run].Descending == columns[0].Descending {
		run++
	}
	expressions, parameters := make([]string, run), make([]string, run)
	for index, column := range columns[:run] {
		expressions[index], parameters[index] = column.expression(), column.parameter(first+index)
	}
	row, place, operator := strings.Join(expressions, ", "), strings.Join(parameters, ", "), columns[0].operator()
	behind := "(" + row + ") " + operator + " (" + place + ")"
	from := "(" + row + ") " + operator + "= (" + place + ")"
	switch columns[0].Empty {
	case EmptyFirst:
		behind = "(" + behind + " or (" + row + " is not null and " + place + " is null))"
		from = "(" + from + " or " + place + " is null)"
	case EmptyLast, EmptyAlwaysLast:
		behind = "(" + behind + " or (" + row + " is null and " + place + " is not null))"
		from = "(" + from + " or " + row + " is null)"
	}
	if run == len(columns) {
		return behind
	}
	return "(" + from + " and (" + behind + " or " + after(columns[run:], first+run) + "))"
}

// Compare is negative where a stands before b in the order, and 0 where they are one place.
func (o Order) Compare(a, b Place) int {
	for index, column := range o.Columns {
		left, right := a[index], b[index]
		if left.held != right.held {
			if right.held == (column.Empty == EmptyFirst) {
				return -1
			}
			return 1
		}
		if by := cmp.Or(cmp.Compare(left.number, right.number), cmp.Compare(left.text, right.text)); by != 0 {
			if column.Descending {
				return -by
			}
			return by
		}
	}
	return 0
}
