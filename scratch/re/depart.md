**`reading-editor`: what differs from the plan, for the architect.** From its implementer.

1. **Bun's answers are no committed file.** The plan has Bun write them beside the fixture, with a flag to renew them. Bazel now builds them as an input of `editorcode_test` and `editorcode_v8_test`, from the same source as the tests. Nothing can be out of date, so nothing checks for it.
2. **The server's writer leaves each sign bare that Go leaves bare.** The list in dispatch://INFRA-8402/comment/14af825d-3419-4be4-a6ae-ebfea103b9df names some of them. R3 allows no sign that Go leaves out, so I compared every sign of 438 short texts with Go, in words, between blanks, at the start of a line, in a heading, in an item and in a cell. The editor now writes no backslash there that Go leaves out. In some places it writes fewer.
3. **The reading decides each spelling.** The writer first writes the whole text in its barest spelling and reads it back. Only where the blocks read otherwise does it write again, and then it reads each paragraph in its place. So no rule can change what a text says.
4. **From 4 KiB on, a paragraph, a heading or a table cell keeps every backslash.** The size is `doctext.EveryEscapeBytes`, and a test holds both codes to the same number. Below it, the writer tries the spelling without them.
5. **A footnote's name has one spelling,** the one that Go writes, such as `[^b_c]`. The editor wrote the name of a definition and the name of its reference in two ways, and then read them as two footnotes.
6. **The comparison needs a row for three spellings.** In each, the editor writes fewer signs than Go, and both codes read both texts alike:
   - a mail address: `<me@example.com>`, where Go writes `[me@example.com](mailto:me@example.com)`;
   - an empty title: `title`, where Go writes `title=""`;
   - a star at the start of a heading or a cell: `# * a`, where Go writes `# \* a`.
7. **The comparison needs a row for three places.** In a table that stands behind blanks, a row starts at its first bar, and in Go at the blank. An unclosed typed block ends before the closing line of the block around it, and in Go behind that line. A task whose words stand on the line below its box starts at the words, and in Go at the box.
8. **One refusal is kept although the editor would read the text right:** a line between link definitions that opens like a title, such as `"KEEP" [b]: /v` under `[a]: /u`. Go refuses it because its parser would lose that line. R3 asks for the same refusals, so the editor refuses it too. It can go when the Go code goes.
