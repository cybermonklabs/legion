//go:build !testhooks

package pmdoc

import "github.com/reearth/ygo/crdt"

func createsStaged() bool { return false }

func countBlockWork(int) {}

type renderCounts struct{}

func (*renderCounts) countCopied(int) {}

func (*renderCounts) countRendered(int) {}

func countReadBack(int) {}

func countPartRead(int) {}

func afterSchemaRun() {}

func countTreeWork(int) {}

func countToken() {}

func countParseWork(int) {}

func countRenderSearch(length, found int) {}

func countUpdateWork(int) {}

func beforeChange(*crdt.Transaction) {}

func countScanWork(int) {}

func countScanSearch(length, found, matchLength int) {}

func countFindWork(int) {}

func countDisplayTreeBuild() {}

func countDisplayNode() {}

func beforeInlineReadBack(string, inlineReader) {}

type readingHooks struct{}

func (*readingHooks) searchesWhole() bool { return false }

func (*readingHooks) skipsShortcuts() bool { return false }

func (*readingHooks) skipsCertainPairs() bool { return false }

func (*readingHooks) afterPartOrder(parts []*readingPart) []*readingPart { return parts }

func (*readingHooks) afterPooledRow(row, _ int) int { return row }

func (*readings) afterPreset(_ *readingPart, preset []int) []int { return preset }

func (*readings) tracePreparation(bool, int, int) {}

func (*readings) traceStart(*readingPart, int) {}

func (*readings) traceStrict(*readingPart, bool, int, int) {}

func (*readings) traceFreeSetup(*readingPart, bool, int, int) {}

func (*readings) traceEdited(*readingPart, *readingSet, bool, int, int) {}

func (*readings) traceLoose(*readingPart, *readingSet, bool, int, int) {}

func (*readings) tracePart(*readingPart, *readingSet, bool, int, int) {}

func (*readings) traceCapped(*readingPart, int) {}

type readingCounts struct{}

func (readingCounts) countCharged(int) {}

func (readingCounts) countVisited() {}

func (*readingWalk) visit() {}
