//go:build !race

package api

import "testing"

func TestRawUseAuditAttackFields(t *testing.T) {
	rawAuditAttackPage(t, `package sample
import "github.com/jackc/pgx/v5/pgxpool"
type sender interface{ Exec(string) }
type holder struct{ conn *pgxpool.Conn; next *holder }
type outer struct{ in holder }
type deep struct{ *holder }
type box[T any] struct{ v T }
type shape struct{ conn *pgxpool.Conn; next *holder }
type leases interface{ Acquire() (*pgxpool.Conn, error) }
type shared struct{}
func (*shared) Acquire() (*pgxpool.Conn, error) { return nil, nil }
func one() *pgxpool.Conn { return nil }
func two() (*pgxpool.Conn, error) { return nil, nil }
func fill(p **pgxpool.Conn) {}
func hold[T leases](l T) { c, _ := l.Acquire(); c.Exec("") } // want generic body
func (h *holder) Exec(sql string) { h.conn.Exec(sql) } // want wrapper send
func (h *holder) handle() *pgxpool.Conn { return h.conn } 
func wrap(h *holder) sender { return h } 
func use(conn *pgxpool.Conn, h *holder, hs []holder, m map[string]*holder, ch chan *pgxpool.Conn, raws []*pgxpool.Conn, o *outer, d *deep, any1 any, sh *shared) {
	var err error
	h.conn, err = two() // want tuple into a field
	h.conn = conn // want field
	hs[0].conn = conn // want element field
	m["a"].conn = conn // want map element field
	o.in.conn = conn // want nested field
	d.conn = conn // want promoted field
	h.conn = <-ch // want receive into a field
	for _, h.conn = range raws { } // want range into a field
	for h.conn = range ch { } // want range channel into a field
	fill(&h.conn) // want address of a field
	*h = holder{conn: conn} // want whole struct store
	_ = holder(shape{conn: conn}) // want converted literal
	_ = &outer{in: holder{conn, nil}} // want nested positional
	_ = []holder{{conn: conn}} // want elided literal
	_ = map[string]holder{"a": {conn: conn}} // want elided map literal
	_ = func() holder { return holder{conn: one()} } // want literal in a return
	switch c := any1.(type) { case *pgxpool.Conn: h.conn = c } // want type switch into a field
	_ = box[holder]{holder{conn: conn}} // want generic box of a holder
	swap := struct{ a, b *pgxpool.Conn }{conn, conn} // want two positional
	h.conn.Exec("delete") // want send through a field
	h.next.conn.Exec("delete") // want send through a nested field
	f := h.conn.Exec // want bound field send
	f("delete")
	var s sender = h.conn // want field to an interface
	s = swap.a // want anonymous field to an interface
	h.handle().Exec("delete") // want send through a getter
	s = h.handle() // want getter to an interface
	hold(sh)
	var l leases = sh // want factory
	_, _, _ = s, l, err
	var quiet any = h
	_ = quiet
	_ = wrap(h)
}
`, 29, map[string]string{
		"generic body":                    "send:Write",
		"wrapper send":                    "send:Write",
		"tuple into a field":              "transfer",
		"field":                           "transfer",
		"element field":                   "transfer",
		"map element field":               "transfer",
		"nested field":                    "transfer",
		"promoted field":                  "transfer",
		"receive into a field":            "transfer",
		"range into a field":              "transfer",
		"range channel into a field":      "transfer",
		"address of a field":              "transfer",
		"whole struct store":              "transfer",
		"converted literal":               "transfer",
		"nested positional":               "transfer",
		"elided literal":                  "transfer",
		"elided map literal":              "transfer",
		"literal in a return":             "transfer",
		"type switch into a field":        "transfer",
		"generic box of a holder":         "transfer",
		"two positional":                  "transfer",
		"send through a field":            "send:Write",
		"send through a nested field":     "send:Write",
		"bound field send":                "send:unknown",
		"field to an interface":           "transfer",
		"anonymous field to an interface": "transfer",
		"send through a getter":           "send:Write",
		"getter to an interface":          "transfer",
		"factory":                         "transfer",
	})
}
