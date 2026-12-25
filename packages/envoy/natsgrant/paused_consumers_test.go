package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestOnlyTheHeldGrantAddsItsRowsPausedConsumers(t *testing.T) {
	paused := []signedrecord.PausedConsumer{
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: "clickhouse-notifications"},
		{Stream: "ENVOY_CONTROL", Consumer: "dispatch"},
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		require.Equal(t, natsgrant.Operator(phase), natsgrant.Operator(phase, paused...), "%s's grant changed with the row's list", phase)
	}
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	want := natsgrant.Permissions{
		Publish: append(slices.Clone(held.Publish),
			"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.clickhouse-notifications",
			"$JS.API.CONSUMER.PAUSE.ENVOY_CONTROL.dispatch"),
		Subscribe: held.Subscribe,
	}
	require.Equal(t, want, natsgrant.Operator(natsgrant.OperatorPhaseHeld, paused...))
}

func TestAPausedConsumerIsOneTokenOfEach(t *testing.T) {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	for _, consumer := range []signedrecord.PausedConsumer{
		{Stream: "*", Consumer: "dispatch"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: "*"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: ">"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: "a.b"},
		{Stream: "ENVOY_NOTIFICATIONS.a", Consumer: "b"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: ""},
		{Stream: "", Consumer: "dispatch"},
		{Stream: "ENVOY_NOTIFICATIONS", Consumer: "a b"},
	} {
		_, ok := natsgrant.PauseSubject(consumer)
		require.False(t, ok, "%+v names one consumer of one stream", consumer)
		require.Equal(t, held, natsgrant.Operator(natsgrant.OperatorPhaseHeld, consumer), "%+v changed the held grant", consumer)
	}
}
