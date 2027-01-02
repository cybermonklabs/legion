**`reading-words`: where the code departs from the plan.** From implementer-11, for the architect. Each point names the plan's words and what the code does instead. None of them drops a requirement. The commits stand on `infra-8402/words-asks-5`, `words-quotes-5` and `words-checks-5`, and their tests still run.

**`reading-asks`**

1. The plan says: where `Same` is true, the written blocks are the ones that a reading gives. The code trusts `Same` only in `verifyAskBlockRoundTrip`, which compares a whole question block. For the question and the options that a caller sends, it always reads the text that was written. That reading applies the rules for new text, which a writing does not: the limits, the types of blocks that may be created, and broken blocks. Each of today's refusals comes from there.
2. `AskBlockWording` and `LostOptionWords` read a stored version through `ReadStored`, which has no limits for new writes. So both now also read a document of more than 65,536 elements. Before, they refused it.

**`reading-quotes`**

3. The plan gives the quote to the codec as `Stored`, `Whole`. The code gives it as `Stored`, `Inside`. A quote is a part of a document, and `Whole` applies the rules for a whole document to it.

**`reading-checks`**

4. The plan stores the new sum in the basis, as `words`. The code stores it beside the basis, as `verification_words`. The release before this one compares the whole basis as JSON. A basis with a key more would end each approval that the new release renews while both run.
5. For the same reason, the two statements in `gate_joined_landed.go` have a condition of their own, `sameVerification`. Where the recorded words are the same, it leaves the old sums out of the comparison. Where the recorded approval has no words, it compares the old sums, as today.
6. `docs/ci_check.go` compares a check with a result recorded by hand in each spelling that the check can be stored in, because that result holds the sum of a text. The refusal at a write (`refuseCICheckBlocks`) uses the Go copy's spelling alone, because no call to the engine may run while the document is locked. So one refusal is missing once the editor's code is on: a write brings back a check with its `ci_check`, a person recorded a result against those exact words, and the two copies spell the check differently. The write is then stored, and the next read of the checks reports the broken rule. Is that enough, or should `reading-open` read the spelling before the lock? Its file `mutation.go` makes the call.
7. A callout in a list keeps its place in the footnote parse when a newly installed block schema would write it otherwise. On `main` the parse loses it, and a test held that. I changed the test: the places are now those of the stored text.
8. The test of a joined approval across a change of the writer stands in `api/tests/legion`, where the approvals are made, and not in `checkapply`. So `legion_test` joins the targets that confirm this block. `documents_test`, `issues_test` and `graph_test` join them too, because their readers changed.
