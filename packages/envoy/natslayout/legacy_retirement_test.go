package natslayout

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

func TestLegacyRelayRetirementCrossesIntoCLIENTSAsOneLiteralRead(t *testing.T) {
	t.Parallel()
	const stream = "KV_envoy_retirements"
	const direct = "$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.legacy-relay"
	first := declared(t, StepFirstHold, Inputs{})
	require.Equal(t, "JETSTREAM", holderOf(first, stream))
	var firstReads []ServiceImport
	for _, imp := range mustAccount(t, first, "CLIENTS").ServiceImports {
		if bus.SubjectContains(imp.LocalSubject(), direct) {
			firstReads = append(firstReads, imp)
		}
	}
	require.Equal(t, []ServiceImport{{Subject: "$JS.API.>", From: "JETSTREAM"}}, firstReads)

	contained := declared(t, StepContainment, Inputs{})
	require.Equal(t, "STORE", holderOf(contained, stream))
	forms := []string{
		"$JS.API.*." + stream, "$JS.API.*." + stream + ".>",
		"$JS.API.*.*." + stream, "$JS.API.*.*." + stream + ".>",
		"$JS.ACK." + stream + ".>", "$JS.FC." + stream + ".>", "$KV.envoy_retirements.>",
	}
	reaches := func(subject string) bool {
		named, _ := jsNames(subject)
		return named == stream || slices.ContainsFunc(forms, func(form string) bool { return natsgrant.SubjectsOverlap(subject, form) })
	}
	var reads []ServiceImport
	clients := mustAccount(t, contained, "CLIENTS")
	for _, imp := range clients.ServiceImports {
		if reaches(imp.Subject) || reaches(imp.LocalSubject()) {
			reads = append(reads, imp)
		}
	}
	require.Equal(t, []ServiceImport{{Subject: direct, From: "STORE"}}, reads)
	for _, imp := range clients.StreamImports {
		require.False(t, reaches(imp.Subject) || reaches(imp.LocalSubject()), "stream import reaches retirement records: %+v", imp)
	}
	store := mustAccount(t, contained, "STORE")
	index := slices.IndexFunc(store.ServiceExports, func(e ServiceExport) bool { return e.Subject == direct })
	require.GreaterOrEqual(t, index, 0)
	require.Contains(t, store.ServiceExports[index].To, "CLIENTS")
	require.Equal(t, Response{}, store.ServiceExports[index].Response)

	var operations []reviewed.SupportedOperation
	for _, operation := range reviewed.SupportedOperations() {
		if operation.Kind == "dispatch" && reaches(operation.Subject) {
			operations = append(operations, operation)
		}
	}
	require.Equal(t, []reviewed.SupportedOperation{{Kind: "dispatch", Operation: "request", Subject: direct, Crosses: true}}, operations)
	for _, step := range declaredSteps {
		require.True(t, operations[0].AppliesTo(string(step)))
	}
	for _, widened := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_retirements.>",
		"$JS.API.STREAM.INFO.KV_envoy_retirements",
		"$JS.API.STREAM.MSG.GET.KV_envoy_retirements",
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_retirements.reader",
		"$KV.envoy_retirements.>",
		"$JS.FC.KV_envoy_retirements.>",
	} {
		require.True(t, reaches(widened), "the import census misses %s", widened)
	}
}
