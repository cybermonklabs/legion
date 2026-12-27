package generichelper

import "github.com/nats-io/nats.go"

type Reader struct{}

func (Reader) Lookup[N name](js nats.JetStreamContext, name N) (result, error) {
	info, err := js.StreamInfo(string(name))
	if err != nil {
		return result{}, err
	}
	return result{text: info.Config.Name}, nil
}

type reader = Reader

// Shelf promotes Lookup through a field that no other package can name.
type Shelf struct{ reader }

func Report(read func(nats.JetStreamContext, string) (result, error), js nats.JetStreamContext, done chan<- string) {
	value, err := read(js, "S")
	if err != nil {
		done <- err.Error()
		return
	}
	done <- value.Text()
}
