package language

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/generichelper"
)

var initializerEffects []string
var firstInitializer = storeReadingInitializer()
var secondInitializer = plainInitializer()

func storeReadingInitializer() func(nats.JetStreamContext) string {
	initializerEffects = append(initializerEffects, "first")
	return func(js nats.JetStreamContext) string {
		_, err := js.StreamInfo("S")
		return text(err)
	}
}

func plainInitializer() string {
	initializerEffects = append(initializerEffects, "second")
	return "plain"
}

func initializerOrdering(js nats.JetStreamContext) []string {
	return append(append([]string(nil), initializerEffects...), secondInitializer, firstInitializer(js))
}

func genericHidden(js nats.JetStreamContext) []string {
	value, err := generichelper.Use(generichelper.LookupHidden, js)
	return []string{value, text(err)}
}
