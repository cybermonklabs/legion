package selection

import (
	"io"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func TestPropertyDepthFiltersIncludeCIAtSimAndAllowEmptySelection(t *testing.T) {
	models := []manifest.Model{{ID: "example", Kind: "quint", Properties: []manifest.Property{
		{Name: "ciOnly", Kind: "hold", Depths: []string{"ci"}},
		{Name: "deepOnly", Kind: "hold", Depths: []string{"deep"}},
		{Name: "both", Kind: "hold"},
	}}}
	seed, samples := "1", 2
	for _, tc := range []struct {
		depth string
		want  []string
	}{
		{"ci", []string{"ciOnly", "both"}}, {"deep", []string{"deepOnly", "both"}}, {"sim", []string{"ciOnly", "both"}},
	} {
		t.Run(tc.depth, func(t *testing.T) {
			opts := Options{All: true, Depth: tc.depth, Jobs: 1}
			if tc.depth == "sim" {
				opts.Seed, opts.Samples = &seed, &samples
			}
			got, err := Select(t.Context(), "", models, opts, nil, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, p := range got[0].Properties {
				names = append(names, p.Name)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatal(names)
			}
			opts.Properties = []string{"deepOnly"}
			got, err = Select(t.Context(), "", models, opts, nil, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) == 1) != (tc.depth == "deep") {
				t.Fatal(got)
			}
		})
	}
}
