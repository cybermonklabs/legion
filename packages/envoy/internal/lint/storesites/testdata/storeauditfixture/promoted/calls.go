package promoted

import "github.com/nats-io/nats.go"

type hidden struct {
	effects *[]string
	done    chan<- struct{}
}

func (value *hidden) Record(text string) {
	*value.effects = append(*value.effects, text)
	if value.done != nil {
		value.done <- struct{}{}
	}
}

type Shell struct{ hidden }

func NewShell(effects *[]string, done chan<- struct{}) Shell {
	return Shell{hidden{effects: effects, done: done}}
}

type inner struct{ *nats.Conn }
type Link struct{ inner }

func NewLink(conn *nats.Conn) Link { return Link{inner{conn}} }
