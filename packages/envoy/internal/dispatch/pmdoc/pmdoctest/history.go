package pmdoctest

// The historical tree contract's fixtures that the tests of more than one package read, each named
// with the packages that read it: docs' source view of a stored version, pmdoc's identity rows and
// api's inventory of the historical tree. Each is the fixture's own literal, never a value a parser
// or the factory computed, so an identity a test expects is a literal too.
const (
	// HistoryA1 is document A1, HIST-1's primary spec; docs, pmdoc and api read it.
	HistoryA1 = "80720000-0000-4000-8000-000000000001"
	// HistoryA1RefKey is A1's ref_key; docs, pmdoc and api read it.
	HistoryA1RefKey = "HIST-1/spec"
	// HistoryA1Markdown is A1's version 1: a requirement whose markdown names its id, and two
	// unnamed requirements of the same words. docs, pmdoc and api read it.
	HistoryA1Markdown = ":::requirement{#r-one}\nCafé 🧪 echo echo.\n:::\n\n:::requirement\nSame words.\n:::\n\n:::requirement\nSame words.\n:::\n"
	// HistoryA2 is document A2, HIST-2's plan; docs and api read it.
	HistoryA2 = "80720000-0000-4000-8000-000000000002"
	// HistoryA10 is document A10, HIST-10's primary spec, whose first version stores no bytes at
	// all; docs and api read it.
	HistoryA10 = "80720000-0000-4000-8000-000000000010"
	// HistoryCollisions saves, on its first two blocks, the id the rule's candidate for its third
	// block is and that candidate's first suffix, so the third, which names no id, takes the
	// second. docs and pmdoc read it.
	HistoryCollisions = ":::requirement{#history-v1-p2}\nReserved.\n:::\n\n:::requirement{#history-v1-p2-c1}\nReserved twice.\n:::\n\n:::requirement\nUnnamed.\n:::\n"
	// HistoryCollisionsDocument is the document whose version 1 HistoryCollisions is; docs and
	// pmdoc read it.
	HistoryCollisionsDocument = "80720000-0000-4000-8000-000000000031"
	// HistoryCollisionsRefKey is that document's ref_key; docs and pmdoc read it.
	HistoryCollisionsRefKey = "HIST-11/spec"
	// HistoryRepeatedIDs names one id on two blocks, which is the first candidate of the third.
	// docs and pmdoc read it.
	HistoryRepeatedIDs = ":::requirement{#history-v1-p2}\nOne.\n:::\n\n:::requirement{#history-v1-p2}\nTwo.\n:::\n\n:::requirement\nThree.\n:::\n"
	// HistoryRepeatedIDsDocument is the document whose version 1 HistoryRepeatedIDs is; docs and
	// pmdoc read it.
	HistoryRepeatedIDsDocument = "80720000-0000-4000-8000-000000000032"
	// HistoryRepeatedIDsRefKey is that document's ref_key; docs and pmdoc read it.
	HistoryRepeatedIDsRefKey = "HIST-12/spec"
)
