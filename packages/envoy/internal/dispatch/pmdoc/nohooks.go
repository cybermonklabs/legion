//go:build !testhooks

package pmdoc

func createsStaged() bool { return false }

func countBlockWork(int) {}

func countReadBack(int) {}

func countParseWork(int) {}

func countRenderSearch(length, found int) {}

func countUpdateWork(int) {}

func countScanWork(int) {}

func countScanSearch(length, found, matchLength int) {}

func countFindWork(int) {}

func countDisplayTreeBuild() {}

func beforeInlineReadBack(string, inlineReader) {}
