package pmdoc

import "testing"

func TestUnbalancedInlineMarksUseCharacterEscapeFacts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		quote string
		want  string
	}{
		{`\*\*word`, ""},
		{`\` + "`word", ""},
		{`\\**word`, "**"},
		{`**word`, "**"},
		{"`word", "`"},
		{"`**word`", ""},
	} {
		got, found := UnbalancedInlineMark(row.quote)
		if got != row.want || found != (row.want != "") {
			t.Errorf("UnbalancedInlineMark(%q) = %q, %t; want %q", row.quote, got, found, row.want)
		}
	}
	const escaped = `\**word`
	policy := drawnRead
	policy.Inline = true
	reading, err := readMarkdown(escaped, readOptions{policy: policy, syntax: true})
	if err != nil {
		t.Fatal(err)
	}
	if reading.syntax.Data == nil || len(reading.syntax.Data.Escapes) == 0 {
		t.Fatal("the escaped delimiter has no character-escape fact")
	}
	reading.syntax.Data.Escapes = nil
	if got, found := unbalancedInlineMarkIn(escaped, reading.syntax); got != "**" || !found {
		t.Fatalf("control with escape facts removed = %q, %t; want the escaped run misidentified", got, found)
	}
}
