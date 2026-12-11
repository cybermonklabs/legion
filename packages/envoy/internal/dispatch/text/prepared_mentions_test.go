package text

import (
	"reflect"
	"testing"
)

func TestPreparedMentionsResolveAgainstEachReadersCurrentState(t *testing.T) {
	t.Parallel()
	const body = "CORE-1 and #q2; dispatch://CORE-1/ask/2a7f1c90; https://dispatch.test/issues/CORE-1."
	origins := NewOrigins("https://dispatch.test")
	prepared := PrepareMentions(body, origins)
	for _, resolver := range []mapResolver{{}, grammarResolver(), {}} {
		got, err := prepared.Resolve(resolver)
		if err != nil {
			t.Fatal(err)
		}
		want, err := Mentions(body, origins, resolver)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("prepared mentions = %+v, want the current resolver's %+v", got, want)
		}
	}
}
