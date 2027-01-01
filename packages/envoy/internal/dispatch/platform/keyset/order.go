// Package keyset pages a list by the place of its last row. A list declares each order it can be read in
// (Order). The package writes that order's ORDER BY and the condition of the rows behind a place, carries
// the place from one page to the next in a token, and cuts the page. Nothing is stored between two pages.
//
// A token is not signed, and its holder can read its values: a changed one names another place of a list that
// its caller may read anyway. So an order holds only values that each caller of the list may see, and the
// list checks anew on each page which rows the caller may see.
//
// An order whose values never change for a row is fixed. In a fixed order, a row that matches from the
// first page to the last comes exactly once, whatever joins or leaves the list between two pages.
package keyset

import (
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

// Empty is where the rows stand that have no value in a column, whatever its direction.
type Empty int

const (
	// EmptyNever says that each row has a value.
	EmptyNever Empty = iota
	// EmptyFirst puts the rows without a value before all others.
	EmptyFirst
	// EmptyLast puts the rows without a value behind all others.
	EmptyLast
)

// Column is one column of an order. SQL is its expression in the list's query.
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
		case EmptyLast:
			terms[index] += " nulls last"
		}
	}
	return strings.Join(terms, ", ")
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
	case EmptyLast:
		behind = "(" + behind + " or (" + row + " is null and " + place + " is not null))"
		from = "(" + from + " or " + row + " is null)"
	}
	if run == len(columns) {
		return behind
	}
	return "(" + from + " and (" + behind + " or " + after(columns[run:], first+run) + "))"
}
