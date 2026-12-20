// Package model declares a table's columns another package's statement is built from.
package model

// EventColumns names the events table and two of its columns, as a row shape does.
var EventColumns = "events (issue_key, seq)" // allowed: no insert in itself
