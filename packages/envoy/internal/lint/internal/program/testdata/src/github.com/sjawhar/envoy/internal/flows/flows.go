package flows // want package:`\Q") internal/flows (declares 4): flows.fake.AfterFunc {uses 0 unfollowed, fills internal/flows.fake.f from 0}; flows.fake.fire {0 k.f -> nothing}; flows.later {pending}; flows.start {0 flows.Clock.AfterFunc -> flows.fake.AfterFunc passes flows.later}; type flows.fake {AfterFunc fire}}\E$`

// Clock's AfterFunc keeps f; fake is its one implementation, which stores f in a field.
type Clock interface{ AfterFunc(f func()) }

type fake struct{ f func() }

func (k *fake) AfterFunc(f func()) { k.f = f }

func (k *fake) fire() { k.f() }

func later() { _ = "delete from doc_settlements_pending where id = $1" }

// start hands later to the interface's AfterFunc, which fills no field.
func start(c Clock) {
	c.AfterFunc(later)
}
