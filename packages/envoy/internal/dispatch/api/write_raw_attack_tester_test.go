//go:build !race

package api

import "testing"

func TestRawUseAuditAttackTester(t *testing.T) {
	rawAuditAttackPage(t, `package sample
import "github.com/jackc/pgx/v5/pgxpool"
type sender interface{ Exec(string) }
type holder[T any] struct{ value T }
type wrap struct{ s sender }
type rawFunc func() *pgxpool.Conn
type server struct{ pool *pgxpool.Pool; next *server }
func (s *server) handle(string) {}
type route struct{ handler func(*server, string) }
type source interface{ Acquire() *pgxpool.Conn }
type lender interface{ AcquireFunc(func(*pgxpool.Conn) error) error }
type factory struct{ pool *pgxpool.Pool }
func (*factory) Acquire() *pgxpool.Conn { return nil }
func (*factory) AcquireFunc(func(*pgxpool.Conn) error) error { return nil }
type dressed struct{ *pgxpool.Conn } // want embedded raw
func acquire(source) {}
func lend(lender) {}
func same[T comparable](a, b T) bool { return a == b }
func one() *pgxpool.Conn { return nil }
func two() (*pgxpool.Conn, bool) { return nil, false }
func take(sender) {}
func begin(b interface{ Exec(string) }, fn func()) {}
func many(...sender) {}
func gen[T sender](t T) { t.Exec("") }
func low[M ~map[string]T, T sender](m M) { for _, t := range m { t.Exec("") } }
func use(pool *pgxpool.Pool, conn *pgxpool.Conn, raws []*pgxpool.Conn, byName map[string]*pgxpool.Conn, ch chan *pgxpool.Conn, box *wrap) {
	var s sender
	keys := map[sender]bool{}
	var out chan sender
	var list []sender
	var arr [2]sender
	ptr := &s
	keys[conn] = true // want map index store
	_ = keys[conn] // want map index read
	delete(keys, conn) // want delete key
	s = conn // want assign
	*ptr = conn // want pointer store
	arr[0] = conn // want array element
	box.s = conn // want field
	out <- conn // want channel send
	s = <-ch // want channel receive
	s, _ = <-ch // want channel receive ok
	s, _ = byName["x"] // want map lookup ok
	s = byName["x"] // want map lookup
	s, _ = two() // want several results
	list = append(list, conn) // want append
	many(conn, conn) // want variadic
	take(conn) // want argument
	take(one()) // want argument of a call
	func(x sender) {}(conn) // want literal call
	_ = func() sender { return conn } // want literal return
	_ = func() (sender, bool) { return two() } // want literal several results
	_ = func() (r sender) { r = conn; return } // want named result
	_ = sender(conn) // want conversion
	_ = any(conn) // want conversion to any
	_ = wrap{conn} // want positional field
	_ = &wrap{s: conn} // want keyed field
	_ = []sender{conn} // want element
	_ = [1]sender{0: conn} // want indexed element
	_ = map[string]sender{"a": conn} // want map value
	_ = holder[sender]{conn} // want generic field
	_ = holder[*pgxpool.Conn]{conn} // want raw type argument
	gen(conn) // want inferred type argument
	low(byName) // want raw type argument in a container
	for _, s = range raws { _ = s } // want range value
	for s = range ch { _ = s } // want range channel
	for _, s = range byName { _ = s } // want range map
	defer take(conn) // want defer
	go take(conn) // want go
	f := conn.Exec // want method value
	_ = f
	conn.Exec("delete from a") // want write
	conn.Unknown() // want unclassified
	_, _ = pool.Begin() // want begin
	_ = pool.AcquireFunc(func(c *pgxpool.Conn) error { take(c); return nil }) // want callback connection
	switch x := any(conn).(type) { case sender: x.Exec("") } // want type switch
	if s == sender(conn) { return } // want comparison conversion
	select { case s = <-ch: default: } // want select receive
	select { case out <- conn: default: } // want select send
	var direct sender = conn // want declaration
	_ = direct
	var pair, _ sender = conn, nil // want declaration of two
	_ = pair
	sender.Exec(conn, "delete from a") // want method expression on an interface
	(*pgxpool.Conn).Exec(conn, "delete from a") // want method expression on a raw type
	bound := sender.Exec
	bound(conn, "delete from a") // want bound method expression called
	nested := map[string][]sender{"a": {conn}} // want nested literal
	_ = nested
	anon := struct{ s sender }{s: conn} // want anonymous struct
	_ = anon
	var hidden any = raws // want slice of raw in an interface
	_ = hidden
	hidden = byName // want map of raw in an interface
	hidden = ch // want channel of raw in an interface
	hidden = one // want function that returns raw in an interface
	hidden = func(c *pgxpool.Conn) {} // want function that takes raw in an interface
	hidden = &conn // want pointer to a raw variable
	hidden = struct{ c *pgxpool.Conn }{conn} // want struct that holds raw in an interface
	hidden = [1]*pgxpool.Conn{conn} // want array of raw in an interface
	_ = holder[[]*pgxpool.Conn]{raws} // want slice of raw as a type argument
	back, ok := hidden.(*pgxpool.Conn) // want two-value assertion
	_, _ = back, ok
	backs, _ := hidden.([]*pgxpool.Conn) // want assertion to a slice of raw
	_ = backs
	switch y := hidden.(type) { case *pgxpool.Conn: y.Release() } // want type switch to raw
	pg := conn.PgConn() // want lower handle taken
	pg.Exec("delete from a") // want write on the lower handle
	_ = pg.Frontend() // want protocol handle taken
	_ = conn.Hijack() // want hijack
	begin(conn, nil) // want helper that begins
	made := new(pgxpool.Conn)
	_ = made
	lazy := rawFunc(one) // want conversion of a function that returns raw
	made2 := &factory{pool} // want raw kept in a field
	acquire(made2) // want factory as a raw-returning interface
	lend(made2) // want factory as a callback-lending interface
	var from source = made2 // want factory assigned to a raw-returning interface
	acquire(from)
	keep := made2.Acquire
	take(keep()) // want call through a bound raw-returning method
	srv := &server{pool: pool} // want raw kept in a field
	all := []*server{srv, srv.next}
	all = append(all, srv)
	seen := map[*server]bool{srv: true}
	_ = seen[srv.next] || srv == srv.next || same(srv, srv.next)
	table := []route{{handler: (*server).handle}, {handler: func(s *server, _ string) {}}}
	_ = table
	var plain any = srv
	_ = plain
	var w any = dressed{conn} // want dressed raw
	_ = w
	take(lazy()) // want call through a raw function value
	conn.Release()
}
var global sender = one() // want package variable
var table = map[string]sender{"x": one()} // want package map
`, 82, map[string]string{
		"embedded raw":                      "embedded!",
		"map index store":                   "transfer",
		"map index read":                    "transfer",
		"delete key":                        "transfer",
		"assign":                            "transfer",
		"pointer store":                     "transfer",
		"array element":                     "transfer",
		"field":                             "transfer",
		"channel send":                      "transfer",
		"channel receive":                   "transfer",
		"channel receive ok":                "transfer",
		"map lookup ok":                     "transfer",
		"map lookup":                        "transfer",
		"several results":                   "transfer",
		"append":                            "transfer",
		"variadic":                          "transfer",
		"argument":                          "transfer",
		"argument of a call":                "transfer",
		"literal call":                      "transfer",
		"literal return":                    "transfer",
		"literal several results":           "transfer",
		"named result":                      "transfer",
		"conversion":                        "transfer",
		"conversion to any":                 "transfer",
		"positional field":                  "transfer",
		"keyed field":                       "transfer",
		"element":                           "transfer",
		"indexed element":                   "transfer",
		"map value":                         "transfer",
		"generic field":                     "transfer",
		"raw type argument":                 "generic",
		"inferred type argument":            "generic",
		"raw type argument in a container":  "generic",
		"range value":                       "transfer",
		"range channel":                     "transfer",
		"range map":                         "transfer",
		"defer":                             "transfer",
		"go":                                "transfer",
		"method value":                      "send:unknown",
		"write":                             "send:Write",
		"unclassified":                      "unknown!",
		"begin":                             "send:begin",
		"callback connection":               "transfer",
		"type switch":                       "transfer",
		"comparison conversion":             "transfer",
		"select receive":                    "transfer",
		"select send":                       "transfer",
		"declaration":                       "transfer",
		"declaration of two":                "transfer",
		"method expression on an interface": "send:Write",
		"method expression on a raw type":   "send:Write",
		"bound method expression called":    "transfer",
		"nested literal":                    "transfer",
		"anonymous struct":                  "transfer",
		"slice of raw in an interface":      "transfer",
		"map of raw in an interface":        "transfer",
		"channel of raw in an interface":    "transfer",
		"function that returns raw in an interface":     "transfer",
		"function that takes raw in an interface":       "transfer",
		"pointer to a raw variable":                     "transfer",
		"struct that holds raw in an interface":         "transfer",
		"array of raw in an interface":                  "transfer",
		"slice of raw as a type argument":               "generic",
		"two-value assertion":                           "assertion",
		"assertion to a slice of raw":                   "assertion",
		"type switch to raw":                            "assertion",
		"lower handle taken":                            "handle",
		"write on the lower handle":                     "send:Write",
		"protocol handle taken":                         "handle:unknown",
		"hijack":                                        "handle",
		"helper that begins":                            "transfer",
		"conversion of a function that returns raw":     "transfer",
		"raw kept in a field":                           "transfer",
		"factory as a raw-returning interface":          "transfer",
		"factory as a callback-lending interface":       "transfer",
		"factory assigned to a raw-returning interface": "transfer",
		"call through a bound raw-returning method":     "transfer",
		"dressed raw":                                   "transfer",
		"call through a raw function value":             "transfer",
		"package variable":                              "transfer",
		"package map":                                   "transfer",
	})
}
