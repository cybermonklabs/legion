package text

import (
	"slices"
	"testing"
)

func TestCodeAtOffsetsKeepsTheWholeReadersFenceAndIndentation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		offsets []int
		want []CodeAt
	}{
		{"fence", "~~~\nA\n~~~\nZ", []int{0, 4, 6, 10}, []CodeAt{{}, {FenceChar: '~', FenceWidth: 3}, {FenceChar: '~', FenceWidth: 3}, {}}},
		{"leading mark", "\ufeff```\nA\n```\nZ", []int{3, 7, 9, 13}, []CodeAt{{}, {FenceChar: '`', FenceWidth: 3}, {FenceChar: '`', FenceWidth: 3}, {}}},
		{"indented", "    A\n\nZ", []int{0, 4, 7}, []CodeAt{{}, {Indented: true}, {}}},
		{"closed container", "> ~~~\n> A\n\nZ", []int{0, 8, 12}, []CodeAt{{}, {FenceChar: '~', FenceWidth: 3}, {}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := CodeAtOffsets(row.body, row.offsets); !slices.Equal(got, row.want) {
				t.Fatalf("contexts = %#v, want %#v", got, row.want)
			}
		})
	}
}
