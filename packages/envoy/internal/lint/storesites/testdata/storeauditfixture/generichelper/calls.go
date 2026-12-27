package generichelper

import "github.com/nats-io/nats.go"

func LookupAs[T any, N ~string](js nats.JetStreamContext, name N) (T, error) {
	info, err := js.StreamInfo(string(name))
	var zero T
	if err != nil {
		return zero, err
	}
	return any(info).(T), nil
}
