package main

import "github.com/sjawhar/envoy/internal/subjecthelper"

type caller interface {
	Call(verb, stream string) error
}

type publisher interface {
	Publish(subject string) error
}

func main() {
	var c caller = subjecthelper.Sender{}
	_ = c.Call("DELETE", "PROBE")
	var p publisher = subjecthelper.Sender{}
	_ = p.Publish("notifications.probe")
	_ = p.Publish("$JS.API.STREAM.DELETE.PASSED")
}
