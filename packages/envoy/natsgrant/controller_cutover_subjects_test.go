package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestEveryCutoverOperatorSubjectPassesOnlyTheCutoverOperator(t *testing.T) {
	subjects := bus.ControllerProjectionOperatorSubjects("0b9e7e3c-5f0c-4c52-9a55-1f2d3c4b5a69")
	require.Len(t, subjects, 4)
	for _, subject := range subjects {
		operation, found := strings.CutPrefix(subject, bus.ControllerProjectionOperatorPrefix)
		require.True(t, found, subject)
		require.True(t, bus.ConcreteSubject(operation), subject)
		require.NotContains(t, operation, ".", "%s is more than one token under the operator family", subject)
		writers := 0
		for _, builder := range natsgrant.Builders() {
			if !natsgrant.PassesFamily(builder.Grant, subject) {
				writers++
				require.Equal(t, "ControllerCutoverOperator", builder.Name, "%s may publish %s", builder.Name, subject)
			}
		}
		require.Equal(t, 1, writers, "no builder but ControllerCutoverOperator, and that one, may publish %s", subject)
	}
}
