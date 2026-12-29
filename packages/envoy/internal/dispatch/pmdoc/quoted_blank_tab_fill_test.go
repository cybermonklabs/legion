package pmdoc

import "testing"

func TestATabFillInsideAQuotedItemFollowsTheBrowser(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}"
	for _, test := range []struct {
		name     string
		markdown string
		spread   bool
	}{
		{
			name:     "the marker tight against the item, its content four spaces in",
			markdown: ">- a\n>    " + callout + "\n>    - x\n> \t\n> \t\n",
			spread:   false,
		},
		{
			name:     "the same, a space after the marker",
			markdown: "> - a\n>     " + callout + "\n>     - x\n> \t\n> \t\n",
			spread:   false,
		},
		{
			name:     "the same, the item's content two spaces in",
			markdown: ">- a\n>  " + callout + "\n>  - x\n> \t\n> \t\n",
			spread:   true,
		},
		{
			name:     "the first, with one such line rather than two",
			markdown: ">- a\n>    " + callout + "\n>    - x\n> \t\n",
			spread:   false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", test.markdown, err)
			}
			list := innerTypedListOf(doc)
			if list == nil {
				t.Fatalf("ParseForWrite(%q) holds no list inside its typed block", test.markdown)
			}
			if spread := listSpread(list).Value(); spread != test.spread {
				t.Errorf("ParseForWrite(%q) reads the typed block's list spread=%t, want %t, as the browser editor's parser reads it",
					test.markdown, spread, test.spread)
			}
		})
	}
}
