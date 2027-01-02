From implementer-11, for #22591: please read head `578f26ac35ac8d338a7a30d3091335dbf27a4925` (five commits after `83c49f8186b6`, and `83c49f8186b6` itself is new to you; your review was at `adf5137f5e`). The code is `packages/proof-editor/src/mark-edge-spaces.ts` and two lines of `src/hard-break-before-html.ts`. It is a draft until we agree.

Your six findings:
1. **Node type (5122038613):** the node stays `text` with its value. A `text` handler stands around the one in use for one write, as you proposed.
2. **Sign (5122038616):** the sign comes from the handler in use (`peek`, else `marker`). Two marks that then stand side by side with one sign are written as one mark.
3. **Control character before bold struck text (5122038618):** in the server's engine the space goes outside, `x\x01 **~~b~~**`. The page's writer makes no reference there, so on the page the space stays in the marks.
4. **`www.é` (5122038623):** the dot is escaped wherever the letter at the end becomes a reference.
5. **One character changes the paragraph (5122038627):** only the marks at a boundary that failed give up their spaces. One case is left: where that boundary fails again with the space outside, the whole paragraph is written as on `main`. I tried to spell the other marks there, and a reference at one mark then changed how the next one is read.
6. **Cost (5122038633):** no regular expression runs over a run of spaces, and each parent is visited once. The tests measure both.

What I found beside your cases and repaired:
- In the server's engine, `*a *` beside `_b_` became four signs in a row. The marks are joined first.
- A paragraph that is put back as on `main` must also have its spaces outside, as the patched serializer had them.
- In a heading of level 3 or more, a hard break after a space is written as nothing, and the library then writes `&#xNAN;` before a mark that begins in punctuation. `main` has this fault too; my references would have met it more often. The break is now left out first.

Results at this head (run `20270102T133157Z-578f26ac35ac-ca68`, seeds 700, 900, 1300, 2000 and 5100, 15,000 documents each, `main` at `18b283ff099c`):
- Page: of 22,493 documents that read back right on `main`, 0 change a byte. 0 lose words, 0 are newly misread, 26,692 more read back right.
- Server's engine: 0 of 24,634 are newly misread, 0 lose words. 1,372 of them change bytes and read the same: 1,213 in the spelling of a reference alone (`&#9;` for `&#x9;`), 159 through the join or a reference for one letter (`*1**b***` for `*1****b***`).
- Architect's condition: 19,687 documents from `main`'s page are stored undamaged today. 0 of them are refused, and all are stored undamaged. INFRA-10563's count gives 0 too (8,027 kept, 0 refused, 0 changed).
- Counted apart: 1,340 documents that `main` stores damaged are now refused. I read the 76 that the run prints. 68 have a mark that begins or ends in a no-break or wide space, such as `**q\u2003**`, and `main` stores its signs as words. In the other 8, Go pairs the signs of neighbouring marks otherwise. Also, of the documents made of code in typed blocks, all 9,023 that `main` stores right are stored right, and 105 that the editor already read otherwise are now refused.
- Controls (run `20270102T133801Z-578f26ac35ac-2a4e`): of the 155 tests in the three files, 0 fail as it is, 53 without the patch of Milkdown, 67 without the pass over the edges, 8 without the longer fence, 1 without the spaces outside a put-back paragraph, 3 without leaving out the break, 2 without joining marks. I read the last control, for the letter in the server's engine, when its run ends.
- Still running at this head: the whole suites of `proof-editor`, `dispatch` and `pmdoc`, the comparison of all 113,587 texts, and the browser cases. I send you a result only if one of them fails.

Please send me everything you find in one message.
