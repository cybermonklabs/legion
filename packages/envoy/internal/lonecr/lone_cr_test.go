package lonecr_test

import (
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestDiagnosticReplacesOnlyALoneCR(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		input  string
		loneAt []int
	}{
		{name: "empty", input: ""},
		{name: "ordinary", input: "SIDEAAA-SIDEBBB"},
		{name: "lf", input: "SIDEAAA\nSIDEBBB"},
		{name: "crlf", input: "SIDEAAA\r\nSIDEBBB"},
		{name: "multiple_crlf", input: "\r\nSIDEAAA\r\nSIDEBBB\r\n"},
		{name: "literal_backslash_r", input: `SIDEAAA\rSIDEBBB`},
		{name: "leading_lone_cr", input: "\rSIDEAAA", loneAt: []int{0}},
		{name: "interior_lone_cr", input: "SIDEAAA\rSIDEBBB", loneAt: []int{7}},
		{name: "trailing_lone_cr", input: "SIDEAAA\r", loneAt: []int{7}},
		{name: "lone_cr_only", input: "\r", loneAt: []int{0}},
		{name: "consecutive_lone_crs", input: "\r\r", loneAt: []int{0, 1}},
		{name: "lone_cr_before_crlf", input: "SIDEAAA\r\r\nSIDEBBB", loneAt: []int{7}},
		{name: "mixed_crlf_and_lone_cr", input: "SIDEAAA\r\nSIDEBBB\rSIDECCC\r\nSIDEDDD\r", loneAt: []int{16, 33}},
		{name: "mixed_literal_backslash_r_and_lone_cr", input: "SIDEAAA\\r\rSIDEBBB", loneAt: []int{9}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := strings.Clone(tc.input)

			for _, outOfRange := range []int{-100, -1, len(in), len(in) + 1} {
				if lonecr.At(in, outOfRange) {
					t.Errorf("At(%q, %d) = true, want false", in, outOfRange)
				}
			}

			var gotAt []int
			for i := range len(in) {
				if lonecr.At(in, i) {
					gotAt = append(gotAt, i)
				}
			}
			if !slices.Equal(gotAt, tc.loneAt) {
				t.Errorf("At indices for %q = %v, want %v", in, gotAt, tc.loneAt)
			}

			wantLone := len(tc.loneAt) > 0
			if got := lonecr.HoldsALoneCR(in); got != wantLone {
				t.Errorf("HoldsALoneCR(%q) = %v, want %v", in, got, wantLone)
			}

			got := lonecr.Diagnostic(in)
			if wantLone {
				if got != lonecr.LoneCRWords {
					t.Errorf("Diagnostic(%q) = %q, want %q", in, got, lonecr.LoneCRWords)
				}
				return
			}
			if got != in {
				t.Errorf("Diagnostic(%q) = %q, want unchanged input", in, got)
			}
			if unsafe.StringData(got) != unsafe.StringData(in) {
				t.Errorf("Diagnostic(%q) copied unchanged input", in)
			}
		})
	}
}

func TestLoneCRLineFeedsKeepsCRLFPairs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "ordinary", input: "SIDEAAA-SIDEBBB", want: "SIDEAAA-SIDEBBB"},
		{name: "lf", input: "SIDEAAA\nSIDEBBB", want: "SIDEAAA\nSIDEBBB"},
		{name: "crlf", input: "SIDEAAA\r\nSIDEBBB", want: "SIDEAAA\r\nSIDEBBB"},
		{name: "multiple_crlf", input: "\r\nSIDEAAA\r\n\r\n", want: "\r\nSIDEAAA\r\n\r\n"},
		{name: "literal_backslash_r", input: `SIDEAAA\rSIDEBBB`, want: `SIDEAAA\rSIDEBBB`},
		{name: "leading_lone_cr", input: "\rSIDEAAA", want: "\nSIDEAAA"},
		{name: "interior_lone_cr", input: "SIDEAAA\rSIDEBBB", want: "SIDEAAA\nSIDEBBB"},
		{name: "trailing_lone_cr", input: "SIDEAAA\r", want: "SIDEAAA\n"},
		{name: "lone_cr_only", input: "\r", want: "\n"},
		{name: "consecutive_lone_crs", input: "\r\r", want: "\n\n"},
		{name: "lone_cr_before_crlf", input: "SIDEAAA\r\r\nSIDEBBB", want: "SIDEAAA\n\r\nSIDEBBB"},
		{name: "crlf_before_trailing_lone_cr", input: "SIDEAAA\r\nSIDEBBB\r", want: "SIDEAAA\r\nSIDEBBB\n"},
		{name: "mixed_lone_cr_and_crlf", input: "\rSIDEAAA\r\nSIDEBBB\rSIDECCC\r\nSIDEDDD\r", want: "\nSIDEAAA\r\nSIDEBBB\nSIDECCC\r\nSIDEDDD\n"},
		{name: "mixed_literal_backslash_r_and_lone_cr", input: "SIDEAAA\\r\rSIDEBBB", want: "SIDEAAA\\r\nSIDEBBB"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := strings.Clone(tc.input)

			got := lonecr.LoneCRLineFeeds(in)
			if got != tc.want {
				t.Errorf("LoneCRLineFeeds(%q) = %q, want %q", in, got, tc.want)
			}
			if len(got) != len(in) {
				t.Errorf("len(LoneCRLineFeeds(%q)) = %d, want %d", in, len(got), len(in))
			}
			if lonecr.HoldsALoneCR(got) {
				t.Errorf("LoneCRLineFeeds(%q) = %q still holds a lone CR", in, got)
			}
			if tc.want == tc.input && unsafe.StringData(got) != unsafe.StringData(in) {
				t.Errorf("LoneCRLineFeeds(%q) copied unchanged input", in)
			}
		})
	}
}
