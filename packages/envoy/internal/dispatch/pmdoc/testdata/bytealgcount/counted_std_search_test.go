package pmdoc

import _ "unsafe" // for go:linkname

// stdSearchedBytes is internal/bytealg.SearchedBytes, which only genbytealg's overlay declares, so
// only the counted build compiles this file (countedStdToolchain).
//
//go:linkname stdSearchedBytes internal/bytealg.SearchedBytes
func stdSearchedBytes() uint64

func init() { countedStdSearched = stdSearchedBytes }
