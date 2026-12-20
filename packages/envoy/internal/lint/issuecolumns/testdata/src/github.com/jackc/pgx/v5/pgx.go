// Package pgx stands for github.com/jackc/pgx/v5: its Identifier names a table a CopyFrom writes.
package pgx

// Identifier is a table's name, part by part.
type Identifier []string

// Conn copies rows into a table.
type Conn struct{}

// CopyFrom copies rows into the table, its columns named.
func (Conn) CopyFrom(ctx any, table Identifier, columns []string, rows any) (int64, error) {
	return 0, nil
}
