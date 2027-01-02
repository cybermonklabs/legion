**Comparison over all 113,587 texts of 2 January**, in the page, at b31ab9a33949992744ee725da157eb9d5ed66beb against 3e0f77b897b1e1204231ab288a267e395f95dcbf. **At the head aac15d22e1b9129c68ab90775959fc5aef2767d8 a new run gave the same rows:** each of the 113,587 is equal, byte for byte, to its row at b31ab9a339. So every number below holds at that head too.

No text is missing: each side gave 113,587 rows, and the 113,587 ids are all different.

| | Base | b31ab9a339 and aac15d22e1 |
|---|---:|---:|
| Texts that Go's parser refuses | 33,297 | 33,297 |
| **The editor reads another document than Go** | 3,838 | 131 |
| **The editor reads the same document with other list spacing** | 3 | 2 |
| The page's text, read back by the editor, gives another document | 4,023 | 4,117 |
| The page's text, read back by Go, gives another document | 3,815 | 3,802 |
| Go's text, read back by the editor, gives another document | 3,837 | 131 |

The first row of reading differences includes 103 texts that Dispatch never stores, on both sides. They hold an `ask` with something that it may not hold. `pmdoc` takes them, and Dispatch refuses them before it stores them (`seedOf` in `docs/whole_text_writes.go`, with `AskWrittenContentError`). Of the 80,068 texts that Dispatch stores, the editor reads 3,735 as another document at the base and **28** now. It reads 3 with other list spacing at the base and **2** now.

**What must not change did not change.** 68,881 texts read and write alike on both sides at the base. At the head, 0 of them changed in what either side reads or writes, and no text is refused at one side only.

**The page's own text reads back worse in 97 texts,** and better in 21, as counted text by text at 606f5a8b34. All 97 already differed elsewhere at the base, so none is among the 68,881.
- In 92 of them the page's text is the same before and after, and holds a raw carriage return. The page writes `a&#13;b` with the return itself (cause 15 of the plan, which a writer task repairs). The editor used to read that return back as a return. It now reads a space, as Go always did with the same text (cause 3, which this pull request repairs). What the server stores from that text is the same as before.
- In the other 5 the editor now reads the document as the server stores it, and the page's writer loses something of it. At the base, the editor read those 5 otherwise than the server did.

An earlier version of this comment said that the editor read all of these texts otherwise at the base. That was wrong for the 92.

**The 30 stored texts that are left** all differed at the base too.

| Cause | Texts |
|---|---:|
| 21, in Go's reader: a checkbox below its bullet, or a box that holds a line break | 15 |
| 22, in Go's reader: a dash alone right after a link definition | 12 |
| In no cause of the plan yet | 3 |

In two of the three only the list's spacing differs, as in `"- a\nI\n  | - |\n\n- b\n"` and `"- ~~~\n \n-\n\n- a\n"`. In the third the editor reads a table and Go reads text. They go to the plan, and this pull request does not change them.

The rows of both sides and the scripts are named on the Dispatch issue INFRA-10563.
