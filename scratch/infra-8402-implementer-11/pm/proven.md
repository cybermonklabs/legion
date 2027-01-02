**Proven by:** random documents, the 113,587 texts of INFRA-10563's comparison, a real browser, and the package's tests. All ran on the build cluster at `578f26ac35ac`, with `main` at `18b283ff099c` or `4618bd6750d1` beside it.
- **On the page, no text that reads back right today changes.** I made 75,000 random documents in the page, here and on `main` (run `20270102T133157Z-578f26ac35ac-ca68`, seeds 700, 900, 1300, 2000 and 5100). 22,493 of them read back right on `main`. 0 of those change a byte. 0 documents lose words that `main` keeps, and 26,692 more read back right.
- **No document that the server stores undamaged today is refused.** I gave the text of each of those documents to the server's own check, `pmdoc.ParseWritten`. Of the 19,687 that are stored undamaged from `main`'s page, all 19,687 are stored undamaged from this one. The separate count of INFRA-10563 says the same for the server's engine: 8,027 kept on `main`, and 8,027 kept here (same run, `COUNT`).
- **Documents that `main` stores damaged, and that are refused now, are counted apart:** 1,340 of the same documents. I read the 76 that the run prints. 68 have a mark that begins or ends in a no-break or wide space, such as `**q **` with a wide space. `main` stores its signs as words. In the other 8, Go pairs the signs of neighbouring marks otherwise. Of the documents made of code in typed blocks, 105 that the editor already read otherwise are refused now, and all 9,023 that are stored right stay so.
- **In the server's engine, other bytes but the same document.** 0 of 24,634 that read back right on `main` are misread now. 1,372 of them get other bytes: 1,213 in the spelling of a reference alone, and 159 because two marks are joined or one letter becomes a reference.
@@ALL@@
@@BROWSER@@
- **The tests fail without the change.** The three test files of this change hold 155 tests, and all pass. I took out one part at a time and put it back (run `20270102T133801Z-578f26ac35ac-2a4e`):

  | Without | Tests that fail |
  | --- | --- |
  | the patch of Milkdown | 53 |
  | the pass over the edges of marks | 67 |
  | the longer fence | 8 |
  | the spaces outside, in a paragraph written as on `main` | 1 |
  | leaving out a break that is not written | 3 |
  | joining marks of one sign | 2 |
  | the reference that the server's engine needs at a letter | 3 |

**Not proven:**
- I tried the browser cases in Chromium only, not in Firefox or Safari.
- Texts that the editor or Go still misreads after this change have other causes in the plan of INFRA-10563. One is close to this change, and `main` misreads it too: a plain space at the end of a paragraph is lost (`a**b**&#32;`).
- Half an emoji beside a mark that ends in punctuation is not repaired here. #22303 repairs it.
