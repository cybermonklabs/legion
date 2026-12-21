package order // want package:`\Q") internal/order (declares 14): order.a {event}; order.b {event}; order.c {event}; order.e {event}; order.Branches {0 order.a, 1 order.b, 2 order.c after 0}; order.Loop {0 order.a after 0 1, 1 order.b after 0 1, 2 order.c after 0 1}; order.Switch {0 order.a, 1 order.b, 2 order.c after 0}; order.Select {0 order.a, 1 order.b, 2 order.c after 1}; order.Returned {returns 0 (result 0 of call 0) or nil, 0 order.e, 1 order.a}; order.Deferred {0 order.c, 1 order.a defer, 2 order.b go}; order.Arguments {0 order.e, 1 order.take after 0 error 0 (result 0 of call 0)}; order.take {event}; order.Exited {0 order.code exit, 1 order.c after 0}; order.code {event}}\E$`

import "os"

// Each of a, b, c and e appends an event, so the summary keeps it and each call of it.

func a() { _ = "insert into events (name) values ('a')" }

func b() { _ = "insert into events (name) values ('b')" }

func c() { _ = "insert into events (name) values ('c')" }

func e() error {
	_ = "insert into events (name) values ('e')"
	return nil
}

// Branches: the else branch returns, so only a comes before c.
func Branches(ok bool) {
	if ok {
		a()
	} else {
		b()
		return
	}
	c()
}

// Loop: the body is read twice, so on the second pass a comes after b; c comes after both.
func Loop(n int) {
	for range n {
		a()
		b()
	}
	c()
}

// Switch: the second clause ends at panic, and with no default no clause may run, so only a
// comes before c.
func Switch(k int) {
	switch k {
	case 1:
		a()
	case 2:
		b()
		panic("b")
	}
	c()
}

// Select: the first clause returns, and the default runs b, so only b comes before c.
func Select(ch chan int) {
	select {
	case <-ch:
		a()
		return
	default:
		b()
	}
	c()
}

// Returned: a return ends the path, so e's call comes before nothing.
func Returned(ok bool) error {
	if ok {
		return e()
	}
	a()
	return nil
}

// Deferred: a defer and a go statement are passed over, so c comes after neither; their calls
// follow the calls the walk reads.
func Deferred() {
	defer a()
	go b()
	c()
}

// Arguments: an argument's call runs before the call it is passed to.
func Arguments() {
	take(e())
}

func take(err error) { _ = "insert into events (name) values ('take')" }

// Exited: a call in os.Exit's arguments is marked, and the call after the if is not.
func Exited(ok bool) {
	if ok {
		os.Exit(code())
	}
	c()
}

func code() int {
	_ = "insert into events (name) values ('code')"
	return 0
}
