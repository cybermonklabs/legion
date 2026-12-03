package refs

// The names below are what the tests of package refs_test reach for across the package boundary,
// and nothing more: they are part of no package's surface but the test binary's.

// RecordedBlock is recordedBlock, the block and version RecordedBlockTexts keys each text by.
type RecordedBlock = recordedBlock

// RecordedBlockTexts is recordedBlockTexts, the read of the text a version recorded of a block,
// by which respelledBlocks keeps its candidates: a test of the block history holds the bytes it
// reads at an exact version to main's.
var RecordedBlockTexts = recordedBlockTexts
