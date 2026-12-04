// Package graphstore writes the graph, through the database driver.
package graphstore

import "github.com/jackc/pgx/v5"

// Conn is the connection the graph is written on.
type Conn = pgx.Conn
