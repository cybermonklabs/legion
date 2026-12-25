package embedded // want package:`\Q") internal/embedded (declares 3): embedded.plain.Write {event}; embedded.Plain {returns 0 (result 0 of call 0), 0 embedded.Writer.Write -> embedded.plain.Write arg 0 unread}; embedded.Sealed {returns 0 (result 0 of call 0), 0 embedded.Writer.Write -> nothing arg 0 unread}; type embedded.plain {Write}}\E$`

// The package calls Write through Writer and through Sealer, an interface that embeds Writer:
// plain implements Writer alone, so a call through Sealer runs no Write of plain's.

// Writer is what Plain writes through.
type Writer interface {
	Write(id string) error
}

// Sealer is a Writer that can also be sealed.
type Sealer interface {
	Writer
	Seal() error
}

type plain struct{}

// Write appends an event.
func (plain) Write(id string) error {
	_ = "insert into events (id) values ($1)"
	return nil
}

// Plain writes id through w.
func Plain(w Writer, id string) error {
	return w.Write(id)
}

// Sealed writes id through s, which only a Sealer can be.
func Sealed(s Sealer, id string) error {
	return s.Write(id)
}

var _ Writer = plain{}
