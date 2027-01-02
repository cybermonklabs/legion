# Three tests whose expectation or input changed: what `main` does

Run with `zz_suggestion_probe_test.go.txt`: 17 edits, each on a suggestion and on a comment, then a settlement, then an accept with the comment's id as the API gives it.
`main` is `eeefd0527`, #22833 is `603f62b14`, ours is `14c46c4f1`.
`main` and #22833 answered alike in every line.
Brackets show the words that carry the mark.

| Case | On `main` and #22833 | Ours | An accept on `main` | An accept with ours |
|---|---|---|---|---|
| a. `sky.` to `sky now.`, one paragraph | `A [blue ]sky now.`, row quotes `blue sky`, not orphaned | the same | `A GREEN FIELD now.` | the same |
| a. the same, and the words are torn over two paragraphs | `A [blue]`, `[ ]sky now.`, row quotes `blue` | the same for a suggestion; a comment gets ` sky` back | refused | refused |
| a. the whole paragraph is replaced and the sentence changed | orphaned | the same | refused, the mark is gone | the same |
| b. over the end, `the oven,` written again, the sentence changed | `[The baker lights ]the oven,`, row quotes all the words, not orphaned | the same | replaces all the quoted words: `THE COOK HEATS THE STOVE, and the rolls rise.` | the same |
| b. the same, and the sentence stays the same | as the line above | the mark stands on all the words again | as the line above | the same text |
| c. a replace of exactly its words | `[Later]`, row quotes `Later`, not orphaned | the same | the old proposal replaces the new word | the same |

The torn line of `main` comes from the test row on `main` ("white space that an agent leaves of the second half") and not from the probe.
Ours is held by `TestTheHalfOfATornSuggestionGoesBackOnlyInItsOwnSentence`, and cases b and c by `edit_places_test.go`; all are green at `40657ac3a`.

An accept in case b finds its place by the words that the row quotes, so it does not stop at the words that carry the mark.

Where the rule of this branch answers otherwise than `main`, it gives a mark all its words back. No case of the 17 gets worse.

`main` has two faults here that this branch neither makes nor repairs:

- After a replace over the end with other words, the mark and the row hold only the first words. An accept then writes `THE COOK HEATS THE STOVE,a fire, and the loaves rise.`
- After a replace of exactly the suggestion's words (case c), an accept overwrites the agent's newer words.
