package flows // want package:`\Q") internal/flows (declares 13): flows.fake.AfterFunc {uses 0 unfollowed, fills internal/flows.fake.f from 0}; flows.fake.fire {0 k.f -> nothing}; flows.newSender {uses 0 hands 0:0, 0 flows.newSenderOn}; flows.newSenderOn {uses 0 unfollowed, fills internal/flows.sender.send from 0}; flows.sender.run {0 s.send -> flows.write arg 0 "x"}; flows.write {event}; flows.later {pending}; flows.start {0 flows.Clock.AfterFunc -> flows.fake.AfterFunc passes flows.later, 1 flows.newSender after 0 passes flows.write}; flows.handler {returns flows.handler.func@33}; flows.handler.func@33 {0 flows.write}; flows.wrap {returns call 0, 0 flows.handler}; flows.hold {0 flows.wrap}; flows.holder.call {0 h.run -> flows.handler.func@33}; type flows.fake {AfterFunc fire}; type flows.holder {call}; type flows.sender {run}; store internal/flows.holder.run {result flows.hold#0}}\E$`

// Clock's AfterFunc keeps f; fake is its one implementation, which stores f in a field.
type Clock interface{ AfterFunc(f func()) }

type fake struct{ f func() }

func (k *fake) AfterFunc(f func()) { k.f = f }

func (k *fake) fire() { k.f() }

// sender sends through the field its constructor's parameter fills, which newSender hands on.
type sender struct{ send func(id string) }

func newSender(send func(id string)) *sender { return newSenderOn(send) }

func newSenderOn(send func(id string)) *sender { return &sender{send: send} }

func (s *sender) run() { s.send("x") }

func write(id string) { _ = "insert into events (id) values ($1)" }

func later() { _ = "delete from doc_settlements_pending where id = $1" }

// start hands later to the interface's AfterFunc, which fills no field, and write to the
// constructor, which fills sender.send.
func start(c Clock) *sender {
	c.AfterFunc(later)
	return newSender(write)
}

// handler returns a literal; wrap returns what handler returns.
func handler() func() { return func() { write("y") } }

func wrap() func() { return handler() }

// holder's run holds what wrap returns.
type holder struct{ run func() }

func hold() holder { return holder{run: wrap()} }

func (h holder) call() { h.run() }
