# Document parser test data

`fixtures.json` and `engine-answers.json` describe the current browser editor.
`gen/gen.ts` writes them from the headless engine, including the actual Yjs attributes that the browser writes.
The parse, live-read, update, round-trip and differential tests consume these current files.

`attribute-encodings.json` records a historical comparison of attribute values, edits, JSON and tokens.
Its `fixtures.json` rows read the frozen wire updates in `attribute-encoding-fixtures.json`, not the current generated fixtures.
The frozen collection records its source commit, source-file digest, original row names and update digests.
The comparison checks those original updates against their recorded input digests and expected fields without recapturing them.
A future full attribute-encoding recapture also uses these frozen updates.
Neither file is an output of `gen/gen.ts`.

The historical comparison does not compare current fixture bytes or prove base/head equivalence of every recorded field and edit for the current editor's empty-string image-link defaults.
Current-editor JSON, wire, update and differential tests cover those defaults separately; they do not replace every historical field assertion.
