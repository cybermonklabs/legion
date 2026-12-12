//go:build engineparity

package pmdoc

// The whole-document reads: a stored text (Parse) and a rendering read back (ParseRendering).
func init() {
	parityReaders["parse"] = Parse
	parityReaders["parse_rendering"] = ParseRendering
}
