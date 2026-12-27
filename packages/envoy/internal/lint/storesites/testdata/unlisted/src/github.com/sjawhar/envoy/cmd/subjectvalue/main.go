package main

import "github.com/sjawhar/envoy/internal/subjecthelper"

func main() {
	send := subjecthelper.Sender{}.Call
	_ = send("DELETE", "PROBE")
	publish := subjecthelper.Sender{}.Publish
	_ = publish("notifications.probe")
}
