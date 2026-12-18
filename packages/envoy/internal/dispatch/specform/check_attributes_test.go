package specform

import (
	"reflect"
	"testing"
)

func TestExtractReadsACheckBlocksRunAndItsNegativeControl(t *testing.T) {
	t.Parallel()
	const markdown = `# Release spec

:::requirement{#reject-stale}
The merger refuses a stale head.
:::

:::check{#stale-head serves="dispatch://ACME-1/spec#b-reject-stale" run="Run the merge test against the current head." negative_control="Supply a stale head and expect a refusal."}
Only the current head can merge.
:::
`
	got, err := ExtractDocument("spec.md", 4, markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	var attributes []Text
	for _, text := range got.Texts {
		if text.Kind == KindProcedure || text.Kind == KindFailingExample {
			attributes = append(attributes, text)
		}
	}
	want := []Text{
		{Node: "stale-head", Kind: KindProcedure, Body: "Run the merge test against the current head.", Where: "spec.md version 4"},
		{Node: "stale-head", Kind: KindFailingExample, Body: "Supply a stale head and expect a refusal.", Where: "spec.md version 4"},
	}
	if !reflect.DeepEqual(attributes, want) {
		t.Errorf("check attribute texts = %#v, want %#v", attributes, want)
	}
}
