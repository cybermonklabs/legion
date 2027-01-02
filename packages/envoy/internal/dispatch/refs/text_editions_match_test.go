package refs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func editionParts(pairs ...string) []editionPart {
	parts := make([]editionPart, 0, len(pairs))
	for _, pair := range pairs {
		id, text, told := strings.Cut(pair, "=")
		part := editionPart{id: id, nodeType: "stored"}
		if told {
			part.text = newPartText(text)
		}
		parts = append(parts, part)
	}
	return parts
}

func wholeCut(words string) *wordingCut {
	return newWordingCut(words, func() (string, error) { return words, nil })
}

func matchLines(match textEditionsMatch, wordings ...string) []string {
	bySum := map[string]string{}
	for _, words := range wordings {
		bySum[wholeCut(words).sum] = words
	}
	lines := make([]string, len(match.rows))
	for index, row := range match.rows {
		line := "- "
		if row.number > 0 {
			line = fmt.Sprintf("%d ", row.number)
		}
		line += row.wordsIn
		if row.wording >= 0 {
			line += fmt.Sprintf(" w%d", row.wording)
		}
		for _, part := range row.parts {
			cut := "?"
			if words, kept := bySum[row.sum]; part.from >= 0 && kept {
				cut = string([]rune(words)[part.from:part.to])
			}
			line += fmt.Sprintf(" %s:%s=%q", part.id, part.nodeType, cut)
		}
		lines[index] = line
	}
	return lines
}

// Each case gives the wordings of a comment, the oldest first and the present one last, and the parts
// that the tables of its parts hold at each edition. A line of the result is a row: its edition, where
// its words stand, its wording, and each part with its type and the words that its two places cut out.
// The type "stored" says that the type came from the tables and not from the cut of today.
func TestTextEditionsMatch(t *testing.T) {
	t.Parallel()
	whole := func(words string) *string { return &words }
	for _, tc := range []struct {
		name         string
		wordings     []string
		editions     [][]editionPart
		created      *string
		deleted      bool
		moved        bool
		ofTheMessage int
		want         []string
		gaveUp       int
	}{
		{
			name:     "one edition",
			wordings: []string{"one\n\n- two"},
			editions: [][]editionPart{editionParts("b1=one", "b2=- two")},
			want:     []string{`1 item w0 b1:stored="one" b2:stored="- two"`},
		},
		{
			name:     "an edit takes the cut's order and types for the earlier wording",
			wordings: []string{"- two\n\none", "one"},
			editions: [][]editionPart{editionParts("b1=- two", "b2=one"), editionParts("b2=one")},
			want: []string{
				`1 here w0 b1:bullet_list="- two" b2:paragraph="one"`,
				`2 item w1 b2:stored="one"`,
			},
		},
		{
			name:     "a stored CRLF is read as LF, and the places are in the stored words",
			wordings: []string{"one\r\ntwo\r\n\r\nthree", "one\ntwo\n\nfour"},
			editions: [][]editionPart{editionParts("b1=one\ntwo", "b2=three"), editionParts("b1=one\r\ntwo", "b2=four")},
			want: []string{
				`1 here w0 b1:paragraph="one\r\ntwo" b2:paragraph="three"`,
				`2 item w1 b1:stored="one\ntwo" b2:stored="four"`,
			},
		},
		{
			name:     "of two equal parts the lower number comes first, and in the present edition the stored order holds",
			wordings: []string{"same\n\nmid\n\nsame", "same\n\nsame"},
			editions: [][]editionPart{editionParts("b2=same", "b3=mid", "b10=same"), editionParts("b10=same", "b2=same")},
			want: []string{
				`1 here w0 b2:paragraph="same" b3:paragraph="mid" b10:paragraph="same"`,
				`2 item w1 b10:stored="same" b2:stored="same"`,
			},
		},
		{
			name:     "signs outside the basic plane count as one character",
			wordings: []string{"🦀🦀 é\n\n𝒳", "𝒳"},
			editions: [][]editionPart{editionParts("b1=🦀🦀 é", "b2=𝒳"), editionParts("b2=𝒳")},
			want: []string{
				`1 here w0 b1:paragraph="🦀🦀 é" b2:paragraph="𝒳"`,
				`2 item w1 b2:stored="𝒳"`,
			},
		},
		{
			name:     "a cut by another rule keeps the stored types",
			wordings: []string{"one\n\n  two\n\nthree\n", "three"},
			editions: [][]editionPart{editionParts("b1=one\n\n  two", "b2=three"), editionParts("b2=three")},
			want: []string{
				`1 here w0 b1:stored="one\n\n  two" b2:stored="three"`,
				`2 item w1 b2:stored="three"`,
			},
		},
		{
			name:     "a part that begins another one does not take its place",
			wordings: []string{"ab\nc\nab\n", "x"},
			editions: [][]editionPart{editionParts("b1=ab", "b2=ab\nc"), editionParts("b3=x")},
			want: []string{
				`1 here w0 b2:stored="ab\nc" b1:stored="ab"`,
				`2 item w1 b3:stored="x"`,
			},
		},
		{
			name:     "the longest part first can be wrong, and the search goes back",
			wordings: []string{"aa\nb\nc\naa\nb", "x"},
			editions: [][]editionPart{editionParts("b1=aa", "b2=b\nc", "b3=aa\nb"), editionParts("b4=x")},
			want: []string{
				`1 here w0 b1:stored="aa" b2:stored="b\nc" b3:stored="aa\nb"`,
				`2 item w1 b4:stored="x"`,
			},
		},
		{
			name:     "white space before the first part belongs to none",
			wordings: []string{" \n\n  one", "two"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b2=two")},
			want: []string{
				`1 here w0 b1:stored="one"`,
				`2 item w1 b2:stored="two"`,
			},
		},
		{
			name:     "two wordings with the same parts keep their order",
			wordings: []string{"one\n\ntwo", "one\n\n\ntwo\n", "one\n\ntwo\n\n"},
			editions: [][]editionPart{editionParts("b1=one", "b2=two"), editionParts("b1=one", "b2=two"), editionParts("b1=one", "b2=two")},
			want: []string{
				`1 here w0 b1:paragraph="one" b2:paragraph="two"`,
				`2 here w1 b1:paragraph="one" b2:paragraph="two"`,
				`3 item w2 b1:stored="one" b2:stored="two"`,
			},
		},
		{
			name:     "a wording with the words of the one after it is no edition",
			wordings: []string{"one", "one", "two"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two")},
			want: []string{
				`- next w0`,
				`1 here w1 b1:paragraph="one"`,
				`2 item w2 b1:stored="two"`,
			},
		},
		{
			name:     "a wording that was never an edition has no number",
			wordings: []string{"one", "never", "two"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two")},
			want: []string{
				`1 here w0 b1:paragraph="one"`,
				`- here w1`,
				`2 item w2 b1:stored="two"`,
			},
		},
		{
			name:     "a wording that was never an edition, with the parts of an older one, takes no edition's words",
			wordings: []string{"one", "two", "one", "three"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two"), editionParts("b1=three")},
			want: []string{
				`1 here w0 b1:paragraph="one"`,
				`2 here w1 b1:paragraph="two"`,
				`- here w2`,
				`3 item w3 b1:stored="three"`,
			},
		},
		{
			name:     "an edition that only a new cut made has the words of the next one",
			wordings: []string{"zero", "one\n\ntwo"},
			editions: [][]editionPart{editionParts("b1=zero"), editionParts("b2=one\n\ntwo"), editionParts("b3=one", "b4=two")},
			want: []string{
				`1 here w0 b1:paragraph="zero"`,
				`2 next b2:stored="one\n\ntwo"`,
				`3 item w1 b3:stored="one" b4:stored="two"`,
			},
		},
		{
			name:     "words that nobody kept are lost, and no older wording leans on them",
			wordings: []string{"one", "three"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two"), editionParts("b1=three")},
			want: []string{
				`1 here w0 b1:paragraph="one"`,
				`2 lost b1:stored="?"`,
				`3 item w1 b1:stored="three"`,
			},
		},
		{
			name:     "a lost edition between two equal wordings keeps the older one's words",
			wordings: []string{"one", "one"},
			editions: [][]editionPart{editionParts("b1=gone"), editionParts("b2=one")},
			want: []string{
				`- here w0`,
				`1 lost b1:stored="?"`,
				`2 item w1 b2:stored="one"`,
			},
		},
		{
			name:     "the first wording comes from the event that made the comment",
			wordings: []string{"two"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two")},
			created:  whole("one\n"),
			want: []string{
				`1 event b1:paragraph="one"`,
				`2 item w0 b1:stored="two"`,
			},
		},
		{
			name:     "an event with other words than the first edition's gives nothing",
			wordings: []string{"two"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts("b1=two")},
			created:  whole("other"),
			want: []string{
				`1 lost b1:stored="?"`,
				`2 item w0 b1:stored="two"`,
			},
		},
		{
			name:     "an event with the next wording's words needs no row of its own",
			wordings: []string{"one\n\ntwo"},
			editions: [][]editionPart{editionParts("b1=one\n\ntwo"), editionParts("b2=one", "b3=two")},
			created:  whole("one\n\ntwo"),
			want: []string{
				`1 next b1:stored="one\n\ntwo"`,
				`2 item w0 b2:stored="one" b3:stored="two"`,
			},
		},
		{
			name:     "an edition without a part",
			wordings: []string{"one", " \n"},
			editions: [][]editionPart{editionParts("b1=one"), editionParts()},
			want:     []string{`1 here w0 b1:paragraph="one"`, `2 item w1`},
		},
		{
			name:     "a part that came without its text stands last in an earlier edition and where it stood in the present one",
			wordings: []string{"one\n\nodd\n\ntwo", "one\n\nodd\n\nthree"},
			editions: [][]editionPart{editionParts("b1=one", "b2", "b3=two"), editionParts("b1=one", "b2", "b3=three")},
			want: []string{
				`1 here w0 b1:paragraph="one" b3:paragraph="two" b2:stored="?"`,
				`2 item w1 b1:stored="one" b2:stored="?" b3:stored="three"`,
			},
		},
		{
			name:     "a part that came without its text in a wording that another rule cut",
			wordings: []string{"one\n\nmore\n\nodd\nodd\n\ntwo", "x"},
			editions: [][]editionPart{editionParts("b1=one\n\nmore", "b2", "b3=two"), editionParts("b4=x")},
			want: []string{
				`1 here w0 b1:stored="one\n\nmore" b3:stored="two" b2:stored="?"`,
				`2 item w1 b4:stored="x"`,
			},
		},
		{
			name:     "a present wording that its parts do not make up has no places",
			wordings: []string{"one two"},
			editions: [][]editionPart{editionParts("b1=other")},
			want:     []string{`1 item w0 b1:stored="?"`},
		},
		{
			name:     "a search without an end is given up",
			wordings: []string{strings.Repeat("a\n", 41), "x"},
			editions: [][]editionPart{editionParts(append(slices.Repeat([]string{"b1=a", "b2=a\na"}, 13), "b3=a  a")...), editionParts("b9=x")},
			want: []string{
				`- here w0`,
				`1 lost` + strings.Repeat(` b1:stored="?" b2:stored="?"`, 13) + ` b3:stored="?"`,
				`2 item w1 b9:stored="x"`,
			},
			gaveUp: 1,
		},
		{
			name:     "a part does not end inside a word",
			wordings: []string{"ab a b\nc", "x"},
			editions: [][]editionPart{editionParts("b1=a", "b2=b a b\nc"), editionParts("b3=x")},
			want: []string{
				`- here w0`,
				`1 lost b1:stored="?" b2:stored="?"`,
				`2 item w1 b3:stored="x"`,
			},
		},
		{
			name:     "a deleted comment takes its numbers by order",
			wordings: []string{"one", "two", ""},
			editions: make([][]editionPart, 3),
			deleted:  true,
			want:     []string{`1 here w0`, `2 here w1`, `3 item w2`},
		},
		{
			name:     "a deleted comment with fewer wordings than editions",
			wordings: []string{"three", ""},
			editions: make([][]editionPart, 4),
			deleted:  true,
			created:  whole("one"),
			want:     []string{`1 event`, `2 lost`, `3 here w0`, `4 item w1`},
		},
		{
			name:     "a deleted comment with more wordings than editions",
			wordings: []string{"one", "same", "same", "two", ""},
			editions: make([][]editionPart, 2),
			deleted:  true,
			want:     []string{`1 here w0`, `- next w1`, `- here w2`, `- here w3`, `2 item w4`},
		},
		{
			name:     "a deleted comment that was a message had its oldest wording before its first edition",
			wordings: []string{"one", "two", ""},
			editions: make([][]editionPart, 2),
			deleted:  true,
			moved:    true,
			want:     []string{`- here w0`, `1 here w1`, `2 item w2`},
		},
		{
			name:         "a deleted comment that was a message, whose words had two editions",
			wordings:     []string{"one", "two", ""},
			editions:     make([][]editionPart, 3),
			deleted:      true,
			moved:        true,
			ofTheMessage: 1,
			want:         []string{`- here w0`, `1 lost`, `2 here w1`, `3 item w2`},
		},
		{
			name:         "a comment that was a message, whose words had two editions",
			wordings:     []string{"one\n\nx", "two\n\nx"},
			editions:     [][]editionPart{editionParts("b1", "b2=x"), editionParts("b1=two", "b2=x")},
			moved:        true,
			ofTheMessage: 1,
			want:         []string{`- here w0`, `1 next b2:paragraph="x" b1:stored="?"`, `2 item w1 b1:stored="two" b2:stored="x"`},
		},
		{
			name:         "the same comment after an edit",
			wordings:     []string{"one\n\nx", "two\n\nx", "three\n\nx"},
			editions:     [][]editionPart{editionParts("b1", "b2=x"), editionParts("b1=two", "b2=x"), editionParts("b1=three", "b2=x")},
			moved:        true,
			ofTheMessage: 1,
			want:         []string{`- here w0`, `1 next b2:paragraph="x" b1:stored="?"`, `2 here w1 b1:paragraph="two" b2:paragraph="x"`, `3 item w2 b1:stored="three" b2:stored="x"`},
		},
		{
			name:     "the same wordings of a comment that was none",
			wordings: []string{"one", "two", ""},
			editions: make([][]editionPart, 2),
			deleted:  true,
			want:     []string{`1 here w0`, `- here w1`, `2 item w2`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cuts []*wordingCut
			for _, words := range tc.wordings {
				cuts = append(cuts, wholeCut(words))
			}
			kept := tc.wordings
			var created *wordingCut
			if tc.created != nil {
				created, kept = wholeCut(*tc.created), append(slices.Clone(kept), *tc.created)
			}
			match, err := matchTextEditions(storedWordings{wordings: cuts, created: created, deleted: tc.deleted, moved: tc.moved, ofTheMessage: tc.ofTheMessage},
				tc.editions, func() error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if got := matchLines(match, kept...); !slices.Equal(got, tc.want) {
				t.Errorf("the rows are\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(tc.want, "\n\t"))
			}
			if match.gaveUp != tc.gaveUp {
				t.Errorf("the search gave up %d wordings, want %d", match.gaveUp, tc.gaveUp)
			}
		})
	}
}
