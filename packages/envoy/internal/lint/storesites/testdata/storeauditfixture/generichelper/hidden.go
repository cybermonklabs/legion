package generichelper

import "github.com/nats-io/nats.go"

type name interface{ ~string }
type result struct{ text string }

func (value result) Text() string { return value.text }
func LookupHidden[N name](js nats.JetStreamContext, name N) (result, error) {
	info, err := js.StreamInfo(string(name))
	if err != nil {
		return result{}, err
	}
	return result{text: info.Config.Name}, nil
}

func Use(read func(nats.JetStreamContext, string) (result, error), js nats.JetStreamContext) (string, error) {
	value, err := read(js, "S")
	return value.Text(), err
}
