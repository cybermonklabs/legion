package docs

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func BenchmarkTheMentionsOfAnEditedVersion(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		fixture := newVersionIndexFixture(b, size)
		tree, err := pmdoc.Parse("First cites dispatch://CORE-1.\n\nLast cites dispatch://CORE-2.\n")
		if err != nil {
			b.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		children := make([]*pmdoc.Node, 0, len(fixture.rendered.tree.Children)+2)
		children = append(children, tree.Children[0])
		children = append(children, fixture.rendered.tree.Children...)
		tree.Children = append(children, tree.Children[1])
		markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
		if err != nil {
			b.Fatal(err)
		}
		index, err := refs.DeriveBlockIndex(context.Background(), fixture.database.Pool, fixture.artifactID, markdown, offsets, refs.BlockIndex{})
		if err != nil {
			b.Fatal(err)
		}
		reader := func() *refs.Reader {
			return refs.NewReader(context.Background(), nil, model.Actor{}, "artifact", fixture.artifactID, testOrigins)
		}
		want := reader().Mentions(markdown)
		got := fixture.service.versionMentions(reader(), markdown, offsets, index, nil)
		internal := 0
		for _, mention := range want {
			if _, ok := refs.TargetOf(mention.Ref); ok {
				internal++
			}
		}
		if !reflect.DeepEqual(got, want) || internal != 2 {
			b.Fatalf("benchmark arms differ: partial %#v; whole %#v", got, want)
		}
		for _, partial := range []bool{false, true} {
			name := "whole"
			if partial {
				name = "blocks"
			}
			b.Run(fmt.Sprintf("bytes=%d/%s", size, name), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(markdown)))
				b.ResetTimer()
				var found []text.Located
				for range b.N {
					if partial {
						found = fixture.service.versionMentions(reader(), markdown, offsets, index, nil)
					} else {
						found = reader().Mentions(markdown)
					}
					if len(found) != len(want) {
						b.Fatal("mention scan lost a reference")
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(len(found)), "mentions/op")
			})
		}
	}
}
