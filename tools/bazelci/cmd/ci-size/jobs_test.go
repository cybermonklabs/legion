package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// memTree is a tree whose files are held in memory.
type memTree map[string]string

func (t memTree) Files() []ciruns.File {
	var out []ciruns.File
	for _, p := range sortedMap(t) {
		out = append(out, ciruns.File{Path: p, Mode: "100644"})
	}
	return out
}

func (t memTree) Read(p string) ([]byte, error) { return []byte(t[p]), nil }

// calledLeg runs one job for each call whose leg is a number of at least 1. A leg left as an
// expression's text compares as NaN, so it would count no job: a smaller number than GitHub's.
const calledLeg = `on:
  workflow_call:
    inputs:
      leg:
        type: number
jobs:
  check:
    if: inputs.leg >= 1
    runs-on: ubuntu-24.04
    steps:
      - run: echo check
`

const calledOnce = `on:
  workflow_call:
    inputs:
      leg:
        type: number
jobs:
  check:
    runs-on: ubuntu-24.04
    steps:
      - run: echo check
`

const calledWide = `on:
  workflow_call:
    inputs:
      wide:
        type: boolean
jobs:
  check:
    if: inputs.wide == true
    runs-on: ubuntu-24.04
    strategy:
      matrix:
        copy: [1,2,3,4,5,6,7,8,9,10,11]
    steps:
      - run: echo check
`

const legs11 = "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11]"
const legs12 = "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]"
const include11 = `[{"leg":1},{"leg":2},{"leg":3},{"leg":4},{"leg":5},{"leg":6},{"leg":7},{"leg":8},{"leg":9},{"leg":10},{"leg":11}]`

// TestMatrixPositions crosses each position of a calling job's matrix (an axis, include, exclude,
// and a value nested in an axis's, include's or exclude's entry) with a literal, an expression
// that resolves on the event, and one that does not (vars). Each row's count is GitHub's, or
// UNRESOLVED; none is smaller.
func TestMatrixPositions(t *testing.T) {
	rows := []struct {
		name   string
		on     string // ci.yaml's on:, flush left; pull_request where empty
		env    string // ci.yaml's env:, flush left
		matrix string // the calling job's strategy.matrix, flush left
		with   string // its with:, flush left; the leg where empty
		called string // the called workflow; calledLeg where empty
		steps  bool   // the job runs a step itself and calls no workflow
		want   string
	}{
		{name: "axis-literal", matrix: "leg: " + legs11, want: "pull_request\t11"},
		{name: "axis-resolves", matrix: "leg: ${{ fromJSON(github.event_name == 'pull_request' && '" + legs11 + "' || '[1]') }}", want: "pull_request\t11"},
		{name: "axis-unresolved", matrix: "leg: ${{ fromJSON(vars.LEGS) }}", want: "pull_request\tUNRESOLVED\tcheck,suite"},
		{name: "axis-multiline", matrix: "leg: |-\n  ${{ fromJSON(github.event_name == 'pull_request'\n    && '" + legs11 + "' || '[1]') }}", want: "pull_request\t11"},

		{name: "include-literal", matrix: "include: " + strings.ReplaceAll(include11, `"leg":`, "leg: "), want: "pull_request\t11"},
		{name: "include-resolves", matrix: "include: ${{ fromJSON(github.event_name == 'pull_request' && '" + include11 + "' || '[]') }}", want: "pull_request\t11"},
		{name: "include-unresolved", matrix: "include: ${{ fromJSON(vars.LEGS) }}", want: "pull_request\tUNRESOLVED\tcheck,suite"},

		{name: "exclude-literal", matrix: "leg: " + legs12 + "\nexclude: [{leg: 12}]", want: "pull_request\t11"},
		{name: "exclude-resolves", matrix: "leg: " + legs12 + "\nexclude: ${{ fromJSON('[{\"leg\":12}]') }}", want: "pull_request\t11"},
		{name: "exclude-unresolved", matrix: "leg: " + legs12 + "\nexclude: ${{ fromJSON(vars.OUT) }}", want: "pull_request\tUNRESOLVED\tcheck,suite"},

		{name: "axis-field-literal", matrix: "copy: " + legs11 + "\nconfig: [{leg: 1}]", with: "leg: ${{ matrix.config.leg }}", want: "pull_request\t11"},
		{name: "axis-field-resolves", matrix: "copy: " + legs11 + "\nconfig: [{leg: \"${{ github.event_name == 'pull_request' && 1 || 0 }}\"}]", with: "leg: ${{ matrix.config.leg }}", want: "pull_request\t11"},
		{name: "axis-field-interpolated", matrix: "copy: " + legs11 + "\nconfig: [{leg: \"1${{ github.event_name == 'pull_request' && '1' || '0' }}\"}]", with: "leg: ${{ matrix.config.leg }}", want: "pull_request\t11"},
		{name: "axis-field-unresolved", matrix: "copy: " + legs11 + "\nconfig: [{leg: \"${{ vars.LEG }}\"}]", with: "leg: ${{ matrix.config.leg }}", want: "pull_request\tUNRESOLVED\tcheck,suite"},

		{name: "include-field-literal", matrix: "copy: " + legs11 + "\ninclude: [{leg: 1}]", want: "pull_request\t11"},
		{name: "include-field-resolves", matrix: "copy: " + legs11 + "\ninclude: [{leg: \"${{ github.event_name == 'pull_request' && 1 || 0 }}\"}]", want: "pull_request\t11"},
		{name: "include-field-unresolved", matrix: "copy: " + legs11 + "\ninclude: [{leg: \"${{ vars.LEG }}\"}]", want: "pull_request\tUNRESOLVED\tcheck,suite"},
		{name: "include-field-multiline", matrix: "copy: " + legs11 + "\ninclude:\n  - leg: |-\n      ${{ github.event_name == 'pull_request'\n        && 1 || 0 }}", want: "pull_request\t11"},

		{name: "exclude-field-literal", matrix: "config: [{leg: 1}, {leg: 2}, {leg: 3}, {leg: 4}, {leg: 5}, {leg: 6}, {leg: 7}, {leg: 8}, {leg: 9}, {leg: 10}, {leg: 11}, {leg: 12}]\nexclude: [{config: {leg: 12}}]", with: "leg: ${{ matrix.config.leg }}", want: "pull_request\t11"},
		{name: "exclude-field-resolves", matrix: "leg: " + legs12 + "\nexclude: [{leg: \"${{ github.event_name == 'pull_request' && 12 || 0 }}\"}]", want: "pull_request\t11"},
		{name: "exclude-field-unresolved", matrix: "leg: " + legs12 + "\nexclude: [{leg: \"${{ vars.OUT }}\"}]", want: "pull_request\tUNRESOLVED\tcheck,suite"},

		// An unresolved position goes to CI_LARGEST_LEGS like an unresolved axis: the declared
		// count, with the legs' values unknown.
		{name: "include-unresolved-declared", env: "CI_LARGEST_LEGS: '{\"suite\": 11}'", matrix: "include: ${{ fromJSON(vars.LEGS) }}", called: calledOnce, want: "pull_request\t11"},
		// A matrix with no leg counts as one leg whose values are unknown: R5's count is an upper
		// bound, and whether GitHub lists a job for such a matrix is not known.
		{name: "include-resolves-empty", matrix: "include: ${{ fromJSON(github.event_name == 'pull_request' && '[]' || '[{\"leg\":1}]') }}", called: calledOnce, want: "pull_request\t1"},
		{name: "include-resolves-empty-read", matrix: "include: ${{ fromJSON(github.event_name == 'pull_request' && '[]' || '[{\"leg\":1}]') }}", want: "pull_request\tUNRESOLVED\tcheck"},
		{name: "axis-resolves-empty", matrix: "leg: ${{ fromJSON(github.event_name == 'pull_request' && '[]' || '[1]') }}", called: calledOnce, want: "pull_request\t1"},
		{name: "exclude-all", matrix: "leg: [1, 2]\nexclude: [{leg: 1}, {leg: 2}]", called: calledOnce, want: "pull_request\t1"},
		{name: "matrix-empty", matrix: "{}", called: calledOnce, want: "pull_request\t1"},
		{name: "matrix-empty-steps", matrix: "{}", steps: true, want: "pull_request\t1"},

		{name: "include-only-json", matrix: "include: ${{ fromJSON('" + include11 + "') }}", called: calledOnce, want: "pull_request\t11"},
		{
			name:   "axis-field-forwarded-input",
			on:     "workflow_dispatch:\n  inputs:\n    full:\n      type: boolean",
			matrix: "config:\n  - enabled: ${{ inputs.full }}",
			with:   "wide: ${{ matrix.config.enabled }}",
			called: calledWide,
			want:   "workflow_dispatch\t11",
		},
		{
			name:   "axis-field-forwarded-multiline",
			on:     "workflow_dispatch:\n  inputs:\n    full:\n      type: boolean",
			matrix: "config:\n  - enabled: |-\n      ${{\n        inputs.full\n        == true\n      }}",
			with:   "wide: ${{ matrix.config.enabled }}",
			called: calledWide,
			want:   "workflow_dispatch\t11",
		},
	}
	indent := func(s, by string) string {
		return by + strings.ReplaceAll(s, "\n", "\n"+by) + "\n"
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			on, with, called := r.on, r.with, r.called
			if on == "" {
				on = "pull_request:"
			}
			if with == "" {
				with = "leg: ${{ matrix.leg }}"
			}
			if called == "" {
				called = calledLeg
			}
			ci := "on:\n" + indent(on, "  ")
			if r.env != "" {
				ci += "env:\n" + indent(r.env, "  ")
			}
			ci += "jobs:\n  suite:\n    strategy:\n      matrix:\n" + indent(r.matrix, "        ")
			if r.steps {
				ci += "    runs-on: ubuntu-24.04\n    steps:\n      - run: echo suite\n"
			} else {
				ci += "    uses: ./.github/workflows/called.yaml\n    with:\n" + indent(with, "      ")
			}
			lines, refused, _ := countJobs(ciruns.NewGraph(memTree{ciYAML: ci, ".github/workflows/called.yaml": called}))
			if len(refused) > 0 {
				t.Fatalf("refused: %v\n%s", refused, ci)
			}
			var got []string
			for _, l := range lines {
				if len(l.unresolved) > 0 {
					got = append(got, l.event+"\tUNRESOLVED\t"+strings.Join(l.unresolved, ","))
				} else {
					got = append(got, fmt.Sprintf("%s\t%d", l.event, l.n))
				}
			}
			if g := strings.Join(got, "\n"); g != r.want {
				t.Errorf("got %q, want %q\n%s", g, r.want, ci)
			}
		})
	}
}
