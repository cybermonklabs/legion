# Edits allowed in a copied file

A file under `src/` is a copy when the `sjawhar/proof-sdk` fork's commit 24a5fc94915cda5704897c497af6312c140db40d holds it at the same path; `src/directive-factories.ts` and `src/html-flow.ts` are copies from micromark (below), and the rest are legion's own.
That commit stays the audit source when the upstream pin (`docs/upstream.md`) moves.
The copies keep their MIT license (`LICENSE`), as do the declarations the upstream tarball packs beside the fork's sources; legion's own files, `scripts/` and `tests/` are Apache-2.0.

A file copied from the fork differs from its counterpart only by the kinds of edit below, and by no others.
Its record under `copies/diffs/` holds that difference, and `bun run check:copies` holds the copy to it (below, "The copies check"): every hunk of a record is one of these kinds.
Biome formats, lints and organizes the copies as it does every file of `src/`, and the check formats both sides of a copy before it compares them, so a format change is never a difference.

1. The import specifiers of upstream modules.

2. `bun test` registration in the copied suites: `src/tests/harness.ts` replaces each file's own `test()` tally and its `process.exit` tail.

3. `src/tests/headless-no-dom.test.ts` imports `../lib-headless.js` in place of the fork's built `dist/headless.js`; its banner, the comment beside that import and the case's name follow.

4. `src/editor/schema/block-ids.ts` extends the upstream code-block and frontmatter schemas itself (`codeBlockSchemaExt`, `frontmatterSchema`) and reads `withDomAttributes` from `./dom-attributes`.

5. `src/editor/schema/block-ids.ts`'s default id generator is `uuidV4` from `./uuid`, in place of `crypto.randomUUID`.

6. The copy-attributes fix in `src/block-schema.ts` and `src/tests/block-schema.test.ts`: `typedBlockSpec` moved out of `blockSchemaPlugins`'s `$nodeSchema` callback and exported, `attributeText` lifted out of `markdownAttrs`, the new `domAttributeName`, `domAttrs` and `parsedDomAttrs`, the parse rule's `getAttrs` and `contentElement`, the `withDomAttributes` wrapper on `toDOM`, and the suite's cases for all of it.

7. `src/lib.ts` installs its peer cursors through `collabCursorPlugin` from `./collab-cursor-plugin` instead of calling `yCursorPlugin` itself.
    It builds the editor a batch of top-level blocks at a time through `./progressive-build`: `constructProofEditor` builds it hidden and empty, its construction's `bind` fills it, `createProofEditor` runs the two back to back, and the options and handle members that build needs (`beforeBuild`, `betweenBatches`, `onBatch`, `reveal`) are new; the peer cursors go in a task of their own once the binding has adopted the build.
    Right after the view exists it puts the editable in the box of `./view-container` (`keepTheEditableInItsBox`), so a change of the plugin set leaves the editable, and the reader's focus, where they are.

8. `src/lib.ts` installs `trailingNewlineInputPlugin` from `./trailing-newline-input`, with a comment naming the typing it takes from the browser.

9. `src/lib.ts` installs `recordMarkHistoryPlugin` from `./record-mark-history`.

10. `src/lib.ts` routes `removeMark` and the new `retypeMark` through `./record-mark-retype`.

11. `src/lib.ts` installs `editorHighlightsPlugin`, routes `setActiveMarks`, `setActiveBlocks`, the pulses of `focusMark` and `focusBlock`, and the handle's new `setBlockMarks` through `./editor-highlights`, and re-exports `BlockMark` from `./display-decorations`.

12. `src/lib.ts` installs `editorChangeDecorationsPlugin`, routes the handle's new `setChangeDecorations` through `./editor-change-decorations`, and re-exports `ChangeDecorations`, `TextDecoration` and `BlockWidget` from `./display-decorations`.

13. `src/lib.ts` installs `referenceDecorationsPlugin`, routes the handle's new `setReferences` through `./reference-decorations`, and re-exports its `EditorReferences`, `ReferenceCandidate` and `ReferenceTarget`; `src/lib.css` holds the rules that draw a reference's title on one line, cut with an ellipsis, and hide the stored text under it.

14. `src/dispatch-marks.ts`'s `dispatchAsk` schema declares `excludes: ''`, so two readers' asks may cover the same text; `removeAskMark` removes that mark's instance by id, not every `dispatchAsk` over its range, and the parse runner closes its own span of nested asks, not every open ask.

15. `src/dispatch-mark-events.ts` reads the mark a click or a hover names from `./record-mark-target` instead of taking the innermost mark span.

16. `src/dispatch-action-bar.ts`'s Comment, Suggest and Ask buttons and its exported `commentOnSelection` take one path, `ActionBarController.act`, which marks nothing for an empty or stale range or a read-only view, and `src/lib.ts` exposes `commentOnSelection` on the handle.

17. Comments on a read-only document.
    `src/lib.ts`'s `readOnly` option and `setReadOnly` give way to the `access` option and `setAccess` (`'edit' | 'comment' | 'read'`), which make the view editable for `'edit'` alone and hand the mode to the bar's own `setAccess`.
    The bar hides itself on a read-only view unless its access is `'comment'` and the selection holds text, and then offers Comment alone, which writes no mark and reports a `quote-comment` action with the selection's range.
    The bar's touch focus loss (`editorLostFocus`) hides it on an editable view alone.
    `src/dispatch-marks.ts`'s `MarkAction` carries the `quote-comment` kind.
    `src/tests/dispatch-action-bar-position.test.ts`'s view double declares `editable: true`, its element double declares `hidden`, and it has a case for a touch view that turns read-only with comment access after losing focus.

18. `src/block-schema.ts` exports `typedBlockRefusal`, the refusal `visit` throws, and `src/lib-headless.ts`'s `readOnly` option reads typed blocks through `remarkReadOnlyDirectives` from `./read-only-directives` in place of `remarkTypedBlocks`, as the `'readOnly'` mode of the parse list's typed-block step (59).

19. `src/lib-headless.ts` takes `renderBlock` and passes it through `createProofSchema` to `blockSchemaPlugins`, as `src/lib.ts` passes it directly, and re-exports `HostBlockRenderer`, with the case in `src/tests/block-schema.test.ts` that a host drawing keeps the block's copy attributes.

20. `src/block-schema.ts`'s `remarkTypedBlocks` reads its source through `markdownSource` from `./typed-block-drawing`, and `src/lib-headless.ts`'s default mode runs `remarkUnfitTypedBlocks` after `remarkTypedBlocks`, as the `'strict'` mode of the parse list's typed-block step (59).

21. Asks whose content breaks the ask's rule.
    `src/lib.ts` installs no `typedBlockRemarkPlugin`: its typed-block step is `remarkLiveTypedBlocks` from `./read-only-directives`, the `'live'` mode of the parse list's typed-block step (59), after the mark plugins, which `src/lib-headless.ts`'s `typedBlocks: 'live'` installs for the live editor's engine (86).
    `src/lib.ts` calls `relaxAskContentCheck(schema)` from `./ask-content` before it binds the shared document, and installs `./ask-content-plugin`'s `keepUnselectedAskBlocks` (`.use(keepUnselectedAskBlocks)`) and its `brokenAskInputGuards` through the view's direct props, composed as kinds 65 and 66 describe.
    `src/lib-headless.ts` builds its schema through `createProofSchema` (`./proof-schema.ts`), which calls `relaxAskContentCheck` after building the schema, and `src/lib-headless.ts`'s `parseMarkdown` and `readOnly` comments name the live editor's step.
    `src/lib-remark-directive-plugin.ts` drops `typedBlockRemarkPlugin`.
    `src/typed-block-commands.ts`'s `retype` and `canRetype` take the body through `retypedBody`, which requires the typed node's content to match it, so a block is never retyped into an ask it cannot be.
    `canRetype` takes no unused schema argument, and its sole call in `blockMenuItems` passes none.

22. `src/lib-remark-directive-plugin.ts` registers `directiveContainerSyntax` from `./directive-container` in place of micromark-extension-directive's flow container; `containerDirectiveSyntax`, that package's import and the `micromark-util-types` import it needed are gone, and the plugin's doc comment says which construct it registers.

23. `src/block-schema.ts`'s default mode refuses a `:::name{...}` paragraph line standing inside `maxDirectiveNesting` directives (imported from `./directive-container`), an opener the tokenizer left as text: `unsupportedDirectiveReason` takes the count of `containerDirective` nodes around the line, which the walk that `rejectUnsupportedDirectiveSyntax` calls (75) counts for each paragraph.

24. `src/directive-factories.ts` joins micromark-extension-directive 4.0.0's `lib/factory-name.js`, `lib/factory-label.js` and `lib/factory-attributes.js` into one module, in that order, each after a comment naming its file, under the package's MIT notice, with the three files' imports in one block at the top and each JSDoc `@import` an `import type`.

25. `src/lib.ts` installs `mermaidCodeBlockPlugin` from `./mermaid-code-block-view` in place of upstream's `mermaidDiagramsPlugin` and takes the host's `drawMermaid` option (typed `MermaidDrawer`, imported from `./mermaid-svg`) for it, and `src/lib.css` drops its `.proof-mermaid-svg` rules, which that view's shadow-root sheet carries.

26. The `block[]` attribute kind, which reads, writes and checks its values through `./block-pointers`.
    In `src/block-schema.ts`: `BlockAttributeKind` gains `block[]`, `BlockAttributeSchema` gains `targets`, `validateBlockSchema` refuses `targets` on any other kind and a `parent` (`PARENT_ATTRIBUTE`, imported from `@legion/contracts`) that is no `block[]` attribute, and `parseAttribute`'s `block[]` case calls `parseBlockPointers` and `attributeText`, with its one conditional expression written as statements, joining the pointers with one space.
    In `src/typed-block-commands.ts`: `TypedBlockCommandContext.documentRef`; `validateValue`'s `block[]` case calling `@legion/contracts`' `blockPointersProblem`, then its `parentProblem`, which refuses a parent holding more than one reference; `findBlock` moved to `./block-pointers`, which returns the first holder of a repeated id; and `insert`, `retype` and `setAttributes` building their transaction first and handing it, with the block it replaces or changes, to `dispatchUnlessRefused`, which throws `blockPointerRefusal`'s refusal before it dispatches, so a refused command leaves the document unchanged.
    `blockPointerRefusal` treats that block's pointers as already held only when its type is unchanged.
    In `src/lib.ts`: `CreateProofEditorOptions.documentRef`, passed to `createTypedBlockCommands`.
    In `src/tests/block-schema.test.ts`: the imports of `DISPATCH_BLOCK_POINTER_VALUES`, `EditorState`, `createTypedBlockCommands` and `validateBlockSchema`, `planTaskSchema`, and the suite's five cases for the kind, the shared table's and the plan task command's driven by `DISPATCH_BLOCK_POINTER_VALUES`.

27. The manifest's `since` and `creatable_since`, read by `src/block-schema.ts`, `src/typed-block-commands.ts` and `src/lib.ts`.
    The `BlockSchema` types name the manifest's nodes and marks and each element's numbers.
    A block the editor makes takes no default of an attribute the editor may not create yet (`typedBlockSpec`'s `version`).
    Such an attribute holds `null`, which y-prosemirror leaves out of the element it writes, where `undefined` would be written as a key with no value, and so does an attribute with no default that manifest version 6 or a later one added (`absentAsNullSince`), staged (its `creatable_since` above its `since`) or read and created from one version, once the editor may create it, so that a build which does not read it is given no key for it (`writtenDefault`, read by `schemaAttrs` and `directiveAttrs`).
    An attribute with no default introduced below version 6 keeps its unset key.
    The markdown a block writes leaves out an attribute that holds `null` (`markdownAttrs`).
    The commands offer, insert, retype into and write only the typed blocks, attributes and enum values the editor may create (`creatable`, `creatableValue`).
    `src/lib.ts`'s `installCreationGate` makes a markdown parse through `parserCtx` (a text/plain paste, a suggestion's accept) and an editable editor's `setMarkdown` throw for content holding a node, mark, typed block, attribute or enum value the editor may not create yet (`assertCreatable`), and puts `creatableDomParser` in `schema.cached`, so an HTML paste or drop reads no such node or mark, and `parsedDomAttrs` reads no typed block's section holding such an attribute or value.
    A read-only editor's `setMarkdown`, the collab sync and the headless engine still read all of them.

28. Editors that write no marks of Proof's own.
    `src/lib.ts`'s `proofMarks` option (true by default): set to `false`, the editor installs neither `authoredTrackerPlugin`, nor `markPopoverPlugin` and `arrowCommentPlugin`, nor `dispatchActionBarPlugin`, and registers no popover hook.
    So it offers no Comment, Suggest or Ask on a selection and writes no mark from one, records no authorship on what a person types, and its `commentOnSelection` answers false; `CreateProofEditorOptions` and `commentOnSelection`'s comment say so.
    Dispatch sets it for a priority's description, which it saves as markdown; `tests/proof-marks.test.ts` holds both settings.

29. A bare `dispatch://` address is read whole by the headless engine and by the live editor's paste and `setMarkdown`: `remarkKeepAddressesWhole` from `./whole-addresses` runs right after remark-gfm, as a plugin of the parse list that `src/lib-headless.ts` registers (59), which the live editor reads through (86).

30. Annotations, casts and assertions that make a file type-check, each of which erases before runtime.

31. `src/lib.ts` imports `linkSchema` from `@milkdown/preset-commonmark` and uses it right before `commonmark`, with a comment saying why, and `src/lib-headless.ts` gets the same `linkSchema`-first order and `new Set(plugins)` deduplication loop through `createProofSchema` (`./proof-schema.ts`), so `link` is the schemas' first mark and a link whose words hold a mark is drawn as one anchor that holds them.

32. `src/lib-headless.ts`'s markdown writer (`serializeProcessor`) installs `remarkWithoutEmptyTexts` from `./without-empty-texts` after `remarkStringify`, with a comment saying why, so the headless engine writes a link that opens a marked run back as the same words.
    The live editor writes through that writer (86), so its writes take the pass too.
    The pass also drops a strong, emphasis or strikethrough that holds nothing once its empty texts are gone, so a mark over no words is written as nothing, and, through legion's own `./undelimitable-marks`, it writes a strong, emphasis or strikethrough as no mark where U+000B or U+0085 stands right inside its delimiter run, or where U+0085 right outside the run keeps the browser's engine from opening or closing it and the mark overlaps another whose run it could pair with; it writes the other marks of such a paragraph with one marker for touching marks of one type and nested so that no junction of their runs stands beside either character, since neither character can be written as a reference that the reader decodes as itself.
    A mark that the engine loses beside U+0085, with no overlapping mark, keeps its delimiters (84).
    For its U+0085 spelling trials, the pass reads through the same engine syntax reader as the hard-break handlers, including the reader's mark-span transforms.

33. The order of each file's `import` and `export … from` declarations, of the names each one lists, and the blank lines between them, as Biome's assist (`organizeImports`) sets it.

34. `src/lib-remark-directive-plugin.ts` writes each of its three `(data.X ??= []).push(…)` as `if (!data.X) data.X = [];` and then `data.X.push(…)`, as Biome's `lint/suspicious/noAssignInExpressions` asks.

35. `src/lib.css` keeps both `white-space` declarations of `.milkdown .editor.ProseMirror`, `pre-wrap` being the fallback of a browser without `break-spaces`, under a `biome-ignore lint/suspicious/noDuplicateProperties` comment that says so.

36. `src/tests/block-ids.test.ts` writes the body of each `forEach` callback in braces, so that it returns nothing, as Biome's `lint/suspicious/useIterableCallbackReturn` asks.

37. `src/lib-remark-frontmatter-plugin.ts`'s `libraryRemarkFrontmatterPlugin` carries no `MilkdownPlugin` annotation, and that type's import from `@milkdown/ctx` is gone: `$remark` answers a pair, its options' context and its plugin, which is no one `MilkdownPlugin`, so the file type-checks without it.

38. Soft breaks read as lines.
    `src/dispatch-soft-breaks.ts` adds `remarkSoftBreakAsLine`, which splits a text node at each soft break around a `break` node (`splitSoftBreaks`).
    `src/lib-headless.ts`'s `parseMarkdown` takes a `softBreaks` policy (`SoftBreaks`, `'space'` by default), whose `'line'` installs it through the parse list's soft-break step (59), and whose `'inline'`, the live editor's paste and suggestion accept (86), reads a soft break as the commonmark preset's hard break drawn as a space, with a processor built for each policy (`buildProcessor`).
    `src/tests/soft-break-import.test.ts` has the case for `'line'`.

39. A reference-style link reads as the inline link its definition gives: `remarkInlineLinksWithSource` from legion's own `./reference-source` runs after `remarkHtmlBlockParagraphs` in `src/lib-headless.ts`'s parse, which the live editor reads through (86), as a plugin of the parse list (59), in place of the commonmark preset's own registration.
    It runs the unchanged `remark-inline-links` transform, then restores the parsed reference's position and data onto its replacement by sibling-array identity and replacement order, so syntax readers keep source facts without changing the dependency's output contract.

40. Raw HTML.
    `remarkStrictHtmlFlow` after the directive plugin and `remarkHtmlBlockParagraphs` after the mark plugins, both from `./html-blocks`, run in `src/lib-headless.ts`'s parse, which the live editor reads through (86), as plugins of the parse list (59): a complete HTML tag opens no block while it interrupts (`src/html-flow.ts`), and a block of HTML reads as a paragraph of its characters.
    `src/lib-headless.ts`'s `parseMarkdown` takes a `rawHtml` policy (`RawHtml`, `'refuse'` by default), whose `'text'` installs `remarkRawHtmlAsText` from `./raw-html` through the parse list's raw-HTML step (59), so an HTML comment draws as nothing.

41. Marks on inline leaves, and links inside links.
    Each document that `src/lib-headless.ts`'s `parseMarkdown` answers, the live editor's `parserCtx` and `setMarkdown` among them (86), and each that `src/lib.ts`'s `setDocumentJSON` reads, goes through `withoutLeafMarks` from `./editor/schema/leaf-marks`, so no inline leaf carries a mark.
    `remarkHoistNestedLinks` from `./nested-links` runs in `src/lib-headless.ts`'s parse, which the live editor reads through (86), as a plugin of the parse list (59), so a link inside a link label stands beside the runs around it.

42. A refused parse or write leaves no broken parser or writer behind: `src/lib-headless.ts`'s `parseMarkdown` drops the parser of a policy whose parse threw, and its doc comment says why; its `serializeMarkdown` builds its writer at its first write and drops it after a write that threw, so the next write builds a fresh one, with a comment saying why; the live editor's `parserCtx` and `setMarkdown` parse, and its `serializerCtx` writes, through them (86).
    `tests/writer-after-refusal.test.ts` holds the write's half, in the headless engine and in the live editor's save.

43. `src/lib-headless.ts`'s `milkdownMarkOpens` counts the marks its parse has opened, through `countMarkOpens` and `withCountedRunner` on each node and mark spec of its schema, for `tests/dispatch-marks.test.ts`.

44. `src/dispatch-marks.ts`'s `normalizeSplitDispatchSpans` and `visit` read each child once and write a parent's children back once (`writeBack`), rather than splicing for each child they move or read.

45. A record mark's placement.
    `src/dispatch-marks.ts`'s `RecordMarkPlacement`, which the selection bar's `MarkAction` carries as `placement`, and which `src/dispatch-action-bar.ts`'s `runAction` reads with `placementOf` from `./record-mark-retype`.
    `src/lib.ts`'s handle's new `remarkMark`, which writes a fresh mark through that module's `remarkRecordMark`, and its re-exports of `RecordMarkPlacement`, `RemarkOutcome` and `RemarkRefusal`.

46. Block ids stamped where an edit changed the document.
    The block-id plugin, which `src/editor/schema/block-ids.ts` held and `./block-ids-plugin.ts` holds now (62), keeps, as its state, how many blocks carry each id (`BlockIdCounts`, `countEveryBlock`, `adjustCount`), reads and stamps only the spans a batch changed (`changedSpans`, `diffSpans`, `mergeSpans`, `forEachInSpans`, `OUTSIDE`), and reports the nodes it read (`setBlockIdVisitCounter`, and `read` in its meta); its doc comments say so.
    `src/tests/block-ids.test.ts` has the case of a batch that deletes a block and copies another.

47. `src/lib.ts`'s handle's new `setDocumentJSON`, which reads a document another reader built through `./document-json`, and its re-exports of `DocumentJSON` and `DocumentMarkJSON`.

48. A destroyed handle.
    Each write on `src/lib.ts`'s handle, the typed-block commands' among them, does nothing once its view is destroyed, and answers so where it answers.
    `destroy` destroys the view before the editor, answers the editor's own teardown as a promise, and does nothing again after its first call; the handle's doc comment says so.

49. `src/lib.ts`'s `focusMark` and `focusBlock` scroll without animation (`FOCUS_SCROLL`), with comments saying why.

50. The reference picker.
    `src/lib.ts` installs `referencePickerPlugin` and routes the handle's new `setReferencePicker` and `insertReference` through `./reference-picker`, and re-exports `EditorReferencePicker`, `ReferenceInsertion`, `ReferencePickerCaret`, and `OfferedReference` from `./reference-decorations`.
    `src/lib.css` caps a reference in a table cell at `24em`, and draws one that opens no page, a `span`, with the cursor of the words around it.

51. `src/lib.ts` installs `caretAfterTypingPlugin` from `./caret-after-typing`, and the install of its peer cursors waits out the reader's composition (`afterTheComposition`) and reads the page first (`readThePage`), both from `./progressive-build`.

52. `src/lib.css` holds the rule that ends a peer's caret label at the caret (`.proof-collab-cursor__label--inward`), which `./collab-cursor-plugin` puts on a label that would pass the end of its box.

53. Readings, and the ask node that holds an ask's answer.
    In `src/block-schema.ts`: the `ask` attribute kind, read through `assertScalarReference` from `./block-pointers` (item 78); a type's `parents`, which `validateBlockSchema` checks, and which put the type in no node group but after the content of each parent it names (`admittedAfterContent`, `typedBlockContent`, `TypedBlockSpecContext`); an attribute whose `markdown` is false, which markdown neither carries nor sets; a server attribute, which holds no default (`writtenDefault`); and a paste of a typed block naming something of another issue than the document's, which is not read as that block (`otherIssueRefusal`, and `blockSchemaPlugins`' `documentRef`).
    In `src/typed-block-commands.ts`: `validateValue`'s `ask` case, `dispatchUnlessRefused`'s `otherIssueRefusal`, and a block menu that offers no type naming parents.
    In `src/lib.ts`: the comment on `documentRef` naming `otherIssueRefusal`, and the pass of `documentRef` to `blockSchemaPlugins`.
    In the suites: `src/tests/block-schema.test.ts`'s cases for the ask attribute, the attribute markdown never carries, the reading, the ask or decision holding readings, and the refusal of another issue; and `src/tests/typed-block-commands.test.ts`'s insert case, whose ask holds no `state`.

54. `src/block-schema.ts` re-exports the `BlockSchema` types from `@legion/contracts` in place of declaring them, with a comment saying why.

55. `src/lib-remark-directive-plugin.ts` calls `boundBlockNesting()` from `./block-nesting` as it loads, and its comments say why.

56. `src/lib.ts` re-exports no `setBlockIdGenerator`, and `src/editor/schema/block-ids.ts`'s comment on it names this package's tests as its callers: no fixture generator of this repository calls it.

57. `src/tests/typed-block-commands.test.ts`'s case that `retypeBlock` leaves a block whose body the typed block's content rule refuses as it is (21's `retype`).

58. `src/lib.ts` installs `clipboardPastePlugin` from `./clipboard-paste`, the paste behaviour a patch of `@milkdown/plugin-clipboard` used to hold, right before `gfm`, with a comment saying why: its paste handler answers before the gfm preset's table plugins and Milkdown's clipboard plugin.

59. One list of remark plugins.
    `src/lib-headless.ts` registers every remark plugin of its parse from the one list of `./remark-plugins`, legion's own, in its order, and imports none of the plugins the list registers; the live editor reads a body through it (86), so the live editor and every display surface read a body alike.
    `src/lib.ts` uses `commonmark` and `gfm` without the remark plugins Milkdown registers in them, each `$remark` whole, its options' context with it, so the paragraph's writer writes an empty paragraph and an empty cell as the headless engine writes them (`PRESET_REMARK_PLUGINS`, `commonmarkPreset` and `gfmPreset`), with a comment saying why, and registers none of the fork's `$remark` plugins (`remarkProofMarksPlugin`, whose import from `proof-sdk-upstream` is gone, `remarkDispatchMarksPlugin`, `libraryRemarkFrontmatterPlugin`, `libraryRemarkDirectivePlugin` and the typed-block step) nor any plugin of the list.
    `src/lib-headless.ts`'s `buildProcessor` registers the list through `applyParseRemarkPlugins` in place of its chain of `.use(...)` calls and its policy branches, and its `serializeProcessor` registers the list's syntax extensions through `applySerializerRemarkPlugins`, in the list's order, in place of remark-gfm, remark-frontmatter and `remarkContainerDirectives`, each with a comment saying why.
    `src/dispatch-soft-breaks.ts`'s comment on `isSoftBreak` says that the one list's soft-break step is either that transform or `remarkLineBreak`'s reading (`'inline'`), never both, so where the transform runs a soft break is a line ending in a text node.
    `src/lib-remark-directive-plugin.ts` drops `libraryRemarkDirectivePlugin` and its `$remark` import, and `src/dispatch-marks.ts` drops `remarkDispatchMarksPlugin` and the `$remark` of its import from `@milkdown/kit/utils`: the list registers the plugins the two wrapped, `remarkContainerDirectives` and `remarkDispatchMarks`, and nothing reads either wrapper.
    `src/lib-remark-frontmatter-plugin.ts` keeps `libraryRemarkFrontmatterPlugin`, which nothing registers either, so that the file stays one of the 23 copies.

60. A load repairs no table.
    `src/lib.ts` puts `proofTableEditingPlugin` from `./table-editing`, legion's own, in `gfm`'s place of `tableEditingPlugin`, and its `setMarkdown` and `setDocumentJSON` set that module's `DOCUMENT_LOAD_META` on the transaction that loads their document, each with a comment saying why: prosemirror-tables' `fixTables` waits for a table's first edit.

61. `src/lib.ts` calls `configureListTab` from `./list-tab` beside `configureDispatchLinks` to remove only Tab and Shift-Tab from the commonmark preset's `listItemKeymap`, and installs `listTabPlugin` after the reference picker.

62. The collab-free display entry (`@legion/proof-editor/display`).
    `src/editor/schema/block-ids.ts` keeps the schema half and `withBlockIds`, and drops the ProseMirror plugin half and its `y-prosemirror` import, which move to `./block-ids-plugin.ts`; `src/tests/block-ids.test.ts` and `src/tests/typed-block-commands.test.ts` import `createBlockIdsPlugin` from `../editor/schema/block-ids-plugin.js`.
    `src/lib-headless.ts` builds its schema through `createProofSchema` (with `MarkdownParsedSpec`) from `./proof-schema.js` instead of calling `Editor.make()`, and imports and re-exports `SoftBreaks` and `RawHtml` from `./markdown-policies.js`.
    `src/lib.ts` imports `blockIdPlugins` from `./editor/schema/block-ids-plugin` and `brokenAskInputGuards` and `keepUnselectedAskBlocks` from `./ask-content-plugin`, with the two comments beside their installation naming `./ask-content-plugin.ts`.

63. What Dispatch's editor widget module and its node views take from the editing entry (`.`), so that the web app imports no editor library itself.
    `src/lib.ts` re-exports `DOMSerializer` and `ProseMirrorNode` from `./display`, `TextSelection` from `@milkdown/kit/prose/state`, `EditorView`, `NodeView`, `NodeViewConstructor` and `ViewMutationRecord` from `@milkdown/kit/prose/view`, and Yjs's `Doc` as `YDoc`.
    It re-exports legion's own `createProofDoc` from `./proof-doc`, `holdEditsToBlock` from `./block-edit-hold`, and `AnchoredBlockView`, `askBlockEditingPlugin`, `editingAskBlockPos`, `portalSlot`, `readingsInOpenAsks`, `readingsInOpenAsksPlugin`, `SlottedBlockView`, `AnchoredBlock`, `AnchoredBlockHost` and `AskStateOf` from `./typed-block-views`.

64. `src/directive-factories.ts`'s `valueUnquoted` stands between a `jscpd:ignore-start` mark, whose line says why, and a `jscpd:ignore-end` mark: micromark repeats `shortcut`'s code there, and the clone gate (`bun run check:clones` in `packages/dispatch`) reads a repeat of 50 tokens and 5 lines as a new copy unless it is marked.

65. The insert menu, the table menu, the table repair, the pending picture and the link address box.
    `src/lib.ts` calls `relaxTableContentCheck(schema)` from `./table-repair` after `relaxAskContentCheck` and before binding the shared document, and installs `.use(tableRepairPlugin)`.
    It installs `.use(tableMenuPlugin)`, `.use(insertMenuPlugin)`, `.use(linkBoxPlugin(opts.blockSchema))` from `./link-box`, and `.use(fileIntakePlugin)`.
    The direct `handleKeyDown` asks `menuKeyDown` before the ask guard; an Undo or Redo key goes before both, through the wrapper that 66 names.
    The handle adds `setInsertHost`, `resolvePendingPicture` (using the editor's `parserCtx`), `removePendingPicture` and `insertPendingPicture`.
    `src/lib.ts` re-exports `EditorInsertHost`, `FileInsertion`, `PendingPicture` and `RetryPlace`.
    `src/lib.css` positions and styles the editor menu, its gutter buttons and the link address box (`.proof-link-box`).
    `src/block-schema.ts` exports `elementVersions`, which `./link-box` reads to find whether the editor may create the link mark.

66. Shared Undo in `src/lib.ts`, through `./shared-undo`.
    `src/lib.ts` takes the `undo` option, `'shared'` or `'local'`, which is `'local'` by default.
    For `'shared'` alone it installs `sharedUndoBatchPlugin` from `./shared-undo` after `keepUnselectedAskBlocks` and 65's plugins.
    Its direct view props are `brokenAskInputGuards`, with 65's `handleKeyDown`, passed through that module's `withSharedUndoKeys` for `'shared'` and through its `withLocalUndoKeys` for `'local'`, so the `view.setProps` that 21 names takes one of the two wrappers, whose `keydown`, and the shared one's `beforeinput`, take an Undo or Redo key before the menus and the ask guards; the comment beside them names `./shared-undo.ts` too.
    For `'shared'` alone it calls that module's `startSharedUndo` in the build's `live`, its `connectWithSharedUndo` in place of `collabService.connect()` in the build's `adopt`, and its `releaseSharedUndo` in `destroy`, after the collab service disconnects.
    For `'local'` it calls that module's `connectWithLocalUndo` in place of `collabService.connect()` in the build's `adopt`.
    `bind` reads the shared document's fragment once, into `fragment`, which it hands to the build, to `startSharedUndo`, to `connectWithSharedUndo` and to `connectWithLocalUndo`.

67. `src/lib.ts` installs `outlinerFoldsPlugin` from `./outliner-folds`, `outlinerActionsPlugin` from `./outliner-actions` and `outlinerControlsPlugin` from `./outliner-controls` after `listTabPlugin`.
    It builds `gfmPreset` from `outlinerGfm` of `./outliner-actions` in place of `@milkdown/preset-gfm`'s `gfm`, which it no longer imports, so the `gfm` that 58, 59 and 60 name is `outlinerGfm`.
    It imports `foldAnchor` from `./fold-anchor`, and the handle's `markOffsets` measures each span's fold anchor (`foldAnchor(span)`) in place of the span itself, so a mark inside a fold takes its fold's place and the read lays out none of what the fold hides.
    `@legion/proof-editor/fold-anchor` exports that DOM-only helper and attribute directly from `src/fold-anchor.ts`, without loading the display schema or editor modules.
    It imports `revealFoldsAt` from `./outliner-folds`, and `focusMark` and `focusBlock` call it on their element before scrolling, so selecting a margin card opens every fold that hides its text.
    `focusMark` and `focusBlock` take a new options argument, `{ reveal?: boolean }`, true by default; with `reveal: false` they call no `revealFoldsAt`, and both scroll to their element's fold anchor (`foldAnchor`) in place of the element, so a host's refocus leaves a fold the reader closed again closed and scrolls to that fold.
    They answer a `boolean` in place of `void`: false where they find no element, at the early return they already had, and true after the pulse, so a host can tell a refocus that first finds its target, which reveals, from one that follows a focus that found it, which does not; their doc comments on the handle say so.
    `src/lib.css` imports `./outliner.css`.
    `src/dispatch-action-bar.ts`'s `getAnchorBox` measures each end of the selection through `coordsOutsideFolds` from `./outliner-folds` in place of `view.coordsAtPos`, so an end a fold hides is measured at its fold and the read lays out none of what the fold hides, and `src/tests/dispatch-action-bar-position.test.ts`'s view doubles declare the `domAtPos` that function reads.

68. `src/lib.ts` installs `sublistOnMarkerLineSchema` from `./empty-list-paragraph` right after the block-id plugins, and `src/lib-headless.ts` gets it right after the block-id schemas through `createProofSchema` (`./proof-schema.ts`).
    `sublistOnMarkerLineSchema` keeps block ids and omits an empty first paragraph before any block other than another paragraph or a sublist, so that block's first line goes on the item's marker line.
    It does so for a sublist only where that line can interrupt a paragraph: the sublist is a bullet list or an ordered list starting at 1, and the first line of its first item holds more than list markers.
    It writes a task that holds another block after a first paragraph written as nothing as a plain item, whatever that block is, which the rules here then take as any other item: a task's box cannot stand before a line break, and no Markdown reads an empty task back as a task.
    It writes every other task as the preset writes it.
    It writes the first item of a list that stands right after a table in a tight list item, where that item opens with an empty paragraph and then another block, without that paragraph too (`opensListRightAfterTable`), so that no marker stands alone on the line right after the table's last row, which a server build before the one engine would take as a row of the table.
    `src/lib-headless.ts` gives its markdown writer that module's `nonInterruptingSublistJoin` as a `join` rule beside its `handlers`, in `serializeProcessor`'s remark-stringify options, and the live editor writes through that writer (86).
    It changes the lines between a list item's blocks in five places.
    It writes no blank line after an item's empty first paragraph, before any block: that paragraph is written as nothing, the marker stands alone on its line, and CommonMark lets an item begin with at most one blank line, so a blank line there would end the item at its marker and every later block would read back outside it.
    It writes one blank line between a quote or a list that ends in a paragraph holding text and a block that cannot open on the line after it, and between two quotes, so that block does not read back as a lazy line of that paragraph or as more of the quote.
    It writes no blank line between a list that ends in an empty item, written as its marker alone, and the next block of the item that holds the list: goldmark, whose block parser the server builds before the one engine read with, ends the item at a blank line after an empty item inside it, so such a build refuses that Markdown, while on the next line every block opens as the item's next block, since the list ends in no paragraph.
    It writes one blank line between a table and a block whose first line would read as one more row of it: a paragraph, another table, a heading written setext, or an ordered list starting at a number other than 1.
    It writes one blank line after a list item's paragraph that holds text, when the block right after that paragraph is a list that cannot interrupt it: an ordered list starting at a number other than 1, or a list whose first item still opens with an empty paragraph followed by nothing or by any block (an item that `sublistOnMarkerLineSchema` writes on its marker's line reaches remark without that paragraph).
    The blank line makes the sublist read back as a list and not as more of the paragraph.
    `src/written-values.ts` registers `quoted-list-spacing.ts` on that same serializer.
    Its join rules preserve the reader's list and item spread in quotes and footnote definitions, where blank lines can belong to an inner list or an item rather than the enclosing list.
    Its quote handler and the directive handler keep the blank lines that spread a container's final list inside that container, with its prefixes.
    The directive handler writes the blank line that spreads a list item above the closing fence of the one typed block the item writes, and writes a typed block holding only an empty paragraph in a list item with no blank line, which would spread the item; `./written-footnotes` opens a footnote definition that is a spread item's only block on the line after its label, for the same reason.
    The footnote handler moves its position tracker to that later line before writing the content, so the blocks' reported spans locate their output there.
    `./written-values` also holds the `list` handler: an ordered list whose start no marker carries is written from 1, and a list whose numbers would pass nine digits repeats its start on every item.
    The list handler writes bullets with `-`, except a bare marker after a table preceded by words uses `*` to avoid a setext underline; it restores the enclosing writer's options afterwards.
    `src/tests/block-schema.test.ts` compares the transcript and ask's option lists with that spelling and checks the ask's question and options on read-back.

69. `src/lib.ts` installs `codeHighlightingPlugin` from `./code-highlighting-plugin`, passes the host's optional `highlightCode`, and re-exports only the `CodeHighlighter` and `CodeToken` types from `./code-highlighting`.
    It colours code with view decorations, without changing document nodes.
    `src/lib.css` replaces the unused Prism token rules with the foreground-only `.proof-code-token` rule.
    Dispatch owns the language table, Shiki worker, request queue and read-only styles.

70. `src/lib.ts` installs `authoredTrackerPlugin` from `./authored-tracker`, legion's own, in place of upstream's.
    It marks only the text a keystroke left in the document, mapped through that keystroke's transactions, so a block's marker that an input rule takes on an empty line (`## `, three backticks and a space, `> `) puts no authorship mark on the next block.
    It also marks, as typed, the current text of a one-line composition begun over a selection, where a read of that composition leaves it at the selection's mapped start, and the full text of a one-line `insertText` over a selection inside one text block where the browser's edit leaves it, so letters the input shares with the selected text carry the mark too; it stops following a composition at a line break, a restart or any other change of the document.

71. `src/lib.ts` installs `caretThroughTheirChangesPlugin` from `./caret-through-their-changes`.

72. `src/lib.ts` installs `caretBeforeEnterPlugin` from `./caret-before-enter`, and right after it `caretOnFocusPlugin` from `./caret-on-focus`.

73. `src/dispatch-action-bar.ts` offers Define beside Comment, Suggest and Ask where the host passes `onDefine`, on every access and only for a selection that holds text: it writes no mark, calls `onDefine` through `ActionBarController.act` and keeps the bar hidden over that selection until it changes, while on a view only read its `mousedown` listener on the editable takes a press inside that selection as a press on words (`pressOnDefinedWords` from `./define-press`); `positionBar` keeps the bar inside the editor's own column where it fits there; and its exported `defineSelection`, which `src/lib.ts` exposes on the handle beside its `onDefine` option, reads the page's selection first (`selectionToDefine` from `./define-press`) and takes the same path, with `tests/define-selection.test.ts` holding both.

74. `src/lib-headless.ts` imports `hardBreakHandlers` from `./hard-break-before-html` and spreads what it answers for the engine's own syntax read without the typed-block step in its markdown writer's `handlers`, in `serializeProcessor`'s remark-stringify options, as its `root`, `break` and `html` handlers, beside `proofMark` and `dispatchMark`, with a comment naming the module; the live editor writes through that writer (86).
    In a paragraph outside a table cell, and in a heading of level 1 or 2, which remark writes setext, its lines as a paragraph's, they write a hard break that stands right before inline HTML as a backslash, a line ending, then the HTML, four spaces past the paragraph's content where the engine opens a block of HTML at the start of the line.
    In a heading of level 3 to 6 and in a table cell, where the default writes a hard break as a space, both handlers write a break before inline HTML, and the HTML, as the defaults do.

75. A paragraph's lines, a task item's first paragraph, and source lines.
    `src/block-schema.ts`'s `rejectUnsupportedDirectiveSyntax` calls `firstRefusedParagraphLine` from `./paragraph-lines`, Legion's own module, once, with the tree, the markdown it was given and `unsupportedDirectiveReason`, and with no filter of reasons.
    That function walks the tree in document order and judges each paragraph's lines as the document service reads them, given the nodes around the paragraph, the count of directives around it and whether the paragraph opens with a checkbox.
    It gives the first line it refuses as the message `line <n>: ` then the reason, or nothing.
    n is that line's number in the document's LF view, counted from the line's offset rather than from the tree's line numbers, which the task extension can leave stale.
    Where it gives a message, the copy throws an error with that message.

76. `src/block-schema.ts` exports `unsupportedDirectiveReason`, the refusal of a paragraph line that `rejectUnsupportedDirectiveSyntax` throws, so that the Markdown writer's escape (`./directive-like-lines`, Legion's own) decides which lines a reader refuses through the reader's own grammar, at no directive around a line.

77. The generic `minutes` attribute kind, with its parser, numeric validator and canonical writer in legion's own `src/minutes-attribute.ts`.
    In `src/block-schema.ts`: `parseAttribute` delegates the kind to that module, the typed-value union admits numbers, `validateBlockSchema` checks numeric defaults, and `attributeText` takes the type and attribute names and delegates minutes for both Markdown and DOM output.
    In `src/typed-block-commands.ts`: `TypedBlockAttributeValue` admits numbers and `validateValue` delegates the kind to the same numeric validator.
    `src/tests/block-schema.test.ts` drives a fixture schema through parsing, editing, JSON, Yjs, Markdown and the DOM copy rules, including zero defaults and refused values.
    Its written-value corpus is `packages/contracts/fixtures/minutes-attribute-values.json`, shared with Go's behavior tests.

78. The scalar `issue` attribute.
    `src/block-schema.ts`'s `parseAttribute` and `src/typed-block-commands.ts`'s `validateValue` call `assertScalarReference` from legion's own `./block-pointers` for both `ask` and `issue`, which throws the attribute's refusal with the reason `scalarReferenceProblem` gives for an invalid value.
    `scalarReferenceProblem` selects `askReferenceProblem` or `issueReferenceProblem` and keeps the command's non-string refusal.
    Issue scalars accept exactly one canonical `dispatch://<KEY>`, including a different child issue.
    They refuse a path, pin, query, fragment or non-string value.
    The existing staged-attribute default remains `null`, and the scalar markdown and DOM serializers keep the reference whole.
    `tests/issue-scalar.test.ts` covers command, paste, roundtrip and creation boundaries.

79. `src/lib.ts` installs `cellLineWidthsPlugin` from `./cell-line-widths-plugin`, with a comment naming `./cell-line-widths.ts`: a hidden box at the end of each table cell holds the cell's one-line width for the host's table rules, written into the box's own DOM, so no transaction redraws the view.

80. A table cell whose column aligns nowhere holds `"none"`.
    `src/lib.ts` installs `liveTableCellSchemas` from `./table-cell-alignment` right after `sublistOnMarkerLineSchema`, with a comment saying why: they replace the block-id plugins' `table_cell` and `table_header` with schemas whose Markdown parser stores `"none"` for a `---` column, where the preset's stores `null`.
    Its `setDocumentJSON` passes the document it rebuilds through that module's `withNullAlignmentsAsNone`, so a cell another reader built with a `null` alignment holds the `"none"` a Markdown load stores, and the comment beside it says so.
    Right after `liveTableCellSchemas` it installs that module's `noneInHeaderCells`, with a comment saying why: a header cell over a body cell a change makes or replaces stores `"none"` too, so an editor of an earlier release, which reads a cell with no alignment as `"left"`, reads the column as this one does.

81. Text under a mark span takes the Markdown writer's own escapes, through legion's own `./proof-mark-writer`.
    `src/lib-headless.ts` imports `proofMarkHandler` from `./proof-mark-writer` in place of the fork's `proof-sdk-upstream/src/formats/remark-proof-marks`, with a comment naming `./proof-mark-writer.ts` above its writer's `proofMark` and `dispatchMark` handlers; the live editor writes through that writer (86).
    `src/dispatch-marks.ts` imports `writeSpanMark` and `spanMarkPeek` from `./proof-mark-writer` and the `State` and `Info` types from `mdast-util-to-markdown`; its `dispatchMarkHandler`'s doc comment names `./proof-mark-writer` as the module of the `proofMarkHandler` registered beside it, and the handler requires the writer's `state` and `info`, writes an ask through `writeSpanMark`, with a comment naming `./proof-mark-writer.ts`, and takes `spanMarkPeek` as its `peek`.
    The fork's inline renderer (`renderInlineNodes`, `renderInlineNode`) and its import of the fork's `proofMarkHandler` are gone, and `renderDispatchMarkNode` writes only the ask's span with no content, the empty span `writeSpanMark` takes, so every child is written by the assembly's Markdown writer.
    `writeSpanMark` keeps the tags each mark's renderer writes, and writes the mark's children through the writer's own phrasing, so the content under any of Proof's five marks or an ask, its text and each link, code span, emphasis or strong in it, is written as the same content without the span's mark.
    It escapes a trailing backslash that would consume the closing tag's `<`.
    An inner emphasis or strong does not change the character after the span: the writer's own phrasing drops its request to encode the character after it, which follows the closing tag.
    `spanMarkPeek` answers a span's first character, `<`, so the writer does not write a nested span again to peek at it.
    `proofMarkHandler` writes an ask inside a Proof mark as the ask's words alone, without its span, as the fork's inline renderer writes it.

82. The selection bar's frame read.
    `src/dispatch-action-bar.ts` imports `createFrameRead` from legion's own `./frame-read` and schedules one position read in the next animation frame instead of reading coordinates inside each `update`.
    The read takes the current view and range, skips a hidden or destroyed bar, a touch selection or an invalid range, and reuses no coordinates from earlier frames.
    `hideBar` and `destroy` cancel a pending read; the scroll and resize handlers keep their own reads.
    `src/tests/dispatch-action-bar-position.test.ts` holds and runs the frame callbacks to check coalescing, the current view and range, fresh coordinates, cancellation and invalid ranges.
    Its cancellation row hides the bar by turning the view read-only with `'read'` access, so the range stays valid and a late callback meets the check for a hidden bar.
    Its existing fine-pointer, two-editor selectionchange and mouse-overrides-coarse rows run the frame before reading the position.
    The fine-pointer row's name, "fine-pointer selections still appear immediately above their selection", becomes "fine-pointer selections show immediately and are positioned above their selection in the next frame", since the position now comes in the next frame.

83. `src/lib.ts` takes `scrollerLabels` (`ScrollerLabels`, re-exported from `./scroller-names`), passes it to `mermaidCodeBlockPlugin`, and installs `scrollerNamesPlugin(opts.scrollerLabels)` so overflowing Mermaid previews, code blocks and tables carry the host's accessible names.

84. The writers' text and the marks written as a delimiter run, through legion's own `./inline-attention`.
    `src/lib-headless.ts` spreads that module's `attentionHandlers` into `serializeProcessor`'s remark-stringify `handlers`, with a comment naming the module, and the live editor writes through that writer (86): its `text` handler, mdast-util-to-markdown's own with the module's additions for the marks beside a text, in place of Milkdown's and of the headless writer's default, the module's `strong` and `emphasis` handlers, written as mdast-util-to-markdown's own are but by a rule that asks the browser's engine, each mark with the marker it holds save where a different run keeps the marks apart (below), in place of Milkdown's, and its `delete` handler, the same handler with `~~`, or with one `~` in that case, in place of remark-gfm's.
    So the writer writes a character beside a delimiter run that would keep the run from opening or closing as a character reference, which the flanking rules read as punctuation, save one whose reference a reader decodes as U+FFFD, and writes a text's leading or trailing space where a reader trims it as `&#x20;`.
    It writes a backslash right before a character it writes as a reference, which would escape the reference's `&`, as `\\`.
    Through `./address-text`, its text handler leaves `@` unescaped inside a bare `dispatch://` address that the reader keeps whole, so the server's source-character address readers still name the same person.
    It writes a line ending beside a run as it is, so that a hard break right before a run stays one, and writes a strong or emphasis with `*` whatever marker it holds, save where a junction, a nesting or a text of delimiter characters alone needs `_`; touching marks of one type over plain text are written as one mark (`mergeWordMarks`, called from `./without-empty-texts`), and a mark held with `_` keeps `_` beside a mark of its own kind written with `*` and where a run of `*` would need every reference that its run of `_` needs, and is written with `*` where a character beside it blocks its run of `_` or where its run of `_` would join a neighbour's into one that does not turn.
    Where a run forms only beside whitespace or punctuation and the character outside it stays as it is, because the readers decode its reference as U+FFFD, it writes an empty link (`./empty-links`) between that character and the run.
    Its `text` handler writes a space or a tab at either edge of a table cell's words as a reference, since the reader trims a cell's edges.
    Where U+0085 right outside a mark's run keeps the engine from opening or closing it, and no other mark of the textblock could pair with that run, it writes a strong or emphasis with `_`, and a strikethrough with one `~`, so that the engine reads the lost mark's runs as text alone and pairs neither with another mark's run.
    It also writes with `_` a strong or emphasis held with `*` beside a touching mark of the other kind where the reference their joined run of `*` would need beside a one-character word would keep that word's other run from forming beside U+0085.
    Where the closing run of `*` of one strong or emphasis touches the opening run of `*` of the next, it writes each character beyond the joined run that is not punctuation as a reference where the run would not close the one mark and open the other, save beside a character on the other side whose reference the reader decodes as U+FFFD, and writes such a character inside a mark nested at that edge as a reference before that mark judges its runs.

85. A letter outside the Basic Multilingual Plane beside a delimiter run, through legion's own `./whole-character-references`.
    `src/lib-headless.ts`'s `serializeProcessor` uses the module's `remarkWholeCharacterReferences` right after `remarkWithoutEmptyTexts` (32), with a comment naming the module, and the live editor writes through that writer (86): where a character that kind 84's writers write as a reference is a letter outside the Basic Multilingual Plane, mdast-util-to-markdown writes one half of its surrogate pair as the reference, and never both, since where the character stands alone between two runs the run after it asks for nothing once the run before it asked for the high half; the writer writes the pair, one half as it is beside the other half's reference, as the reference of the whole character, or as the character itself where the readers decode that reference as U+FFFD, as they do a noncharacter's, and leaves both halves written as references, which literal text such as a code span may hold, as they are.

86. One assembly of the engine, which the live editor reads and writes through.
    `src/lib-headless.ts`'s `createHeadlessProof` takes `schema`, a schema to read into and write from in place of the one it builds, `typedBlocks: 'live'`, the parse list's `'live'` typed-block step (21), and `blockId: null`, which mints no block id.
    Its `parseMarkdown` takes the soft-break policy `'inline'` too (38), one processor per set of policies (`buildProcessor`, `processorOf`, keyed by `ReadPolicy`) serves it and the new `parseSyntax`, which answers the syntax tree once every remark plugin of the parse has run (`SyntaxTree`, `syntaxOf`), and it hands `hardBreakHandlers` the syntax read of the same processor list without the typed-block step (74), so a strict refusal that decides no paragraph's end cannot stop a write.
    `src/lib.ts` builds one such engine on its own schema (`schemaCtx`) once Milkdown's parser and serializer are ready, with its `blockSchema`, `typedBlocks: 'live'` and `blockId: null`, with a comment saying why; it sets `parserCtx` to its `parseMarkdown` with soft breaks `'inline'`, under the creation gate (27), and `serializerCtx` to its `serializeMarkdown`, and its `setMarkdown` parses through it with soft breaks `'space'`.
    In their place `src/lib.ts` drops its own reader and writer: the fork's `remarkStringifyOptionsCtx` handlers and `setMarkdown` processor, `milkdownRemarkPlugins`, `withoutEmptyTextsPlugin`, `wholeCharacterReferencesPlugin`, the `remarkStringifyOptionsCtx` handlers and join of kinds 68, 74, 81, 84 and 88, `installSelfHealingParser`, and the imports of each; `PRESET_REMARK_PLUGINS`' comment says that no read or write of the editor passes through the presets' remark plugins.

87. The JSON engine host's tracing seams.
    `src/lib-headless.ts` accepts `blockId: null`, which skips `withBlockIds`, so a parsed block keeps only the id its Markdown names.
    It takes `wrapSpec`, composed after `withCountedRunner` on the specs `createProofSchema` builds, and `wrapHandlers`, applied to its Markdown writer's handler map.
    The wrappers of legion's own `src/engine-host.ts` record which mdast node each parsed block came from and where each written block's output stands, without changing the parser, serializer or bytes they write.
    Its schema's `viewDoc` callback holds the document only during `serializeMarkdown`, cleared in `finally`, so a reused writer retains no completed document during its next parse or read-back.
88. An autolink's address, through legion's own `./autolink-address`.
    `src/lib-headless.ts` imports `autolinkHandlers` from `./autolink-address` and spreads what it answers for the engine's own syntax reader in `serializeProcessor`'s remark-stringify `handlers` right after `hardBreakHandlers` (74), as its `link` handler; the live editor writes through that writer (86).
    A link that mdast-util-to-markdown's own handler writes as an autolink is written `<`, its address and `>`, with no backslash escape, since the reader reads none inside `<…>`.
    In a table cell, one whose address holds `|` is written in upstream's bracketed form, where the pipe is escaped; so is one whose angle form CommonMark's autolink grammar rejects, such as an email domain label that opens with `-`.
    Upstream's handler writes every link and decides which are autolinks; the writer's own `text` handler writes the text of every other link.
    Where angle brackets split the surrounding text so that the reader adds another link, the email is written bare only where the same reader keeps exactly its link and the surrounding plain text.

89. The facts of the syntax a parse records, and a parse that mints no id.
    `src/lib-headless.ts` re-exports the types of legion's own `./syntax-facts` (`SyntaxFacts` and the fact of each node), which the parse list registers (59), and `parseSyntax`'s comment names them.
    Its `parseMarkdown` takes `mintIds`, true by default, and skips `withBlockIds` for a parse that passes false, so a reading of a text for display keeps only the ids its Markdown names, as `blockId: null` does for every parse of an engine.

90. The document service's reads through the JSON engine host.
    `src/lib-headless.ts` takes `serverChecks`, which its strict parse passes to the parse list (`./server-checks`): the document service's refusals, the first in document order, and a typed block whose content breaks its rule kept as written for the service's own check.
    It takes `inlineBound` too, which a parse without `serverChecks` passes to the parse list: the service's inline-nesting cap and bound alone, which the engine host's display reads set.
    Its `parseMarkdown` takes a fifth argument, `EngineReadOptions` from legion's own `./engine-read-options` (`inline`, and `stored` for a stored version's bare typed block openers), applied to the processor it builds, and keys its processors by all of them.
    It re-exports `readAskBlocks` and `askBlockNodes` from legion's own `./ask-block-reader`, the one reader of a document's question blocks: `askBlockNodes` gives every question block node, and `readAskBlocks` the first of each id.
    Its `parseSyntax` takes a fourth argument, `typedBlocks: "none"`, which reads the same assembly's syntax tree through its processor with no typed-block step, as the writer's own probes do: every container directive stays a directive with every attribute its opening line writes.
    It re-exports `DirectiveAttributeFacts` and `DirectiveAttributesFacts` from legion's own `./syntax-facts`, where each attribute of a container directive's `{…}` stands.

91. Which assembly the live editor's parse and write belong to, through legion's own `./assembly-identity`.
    `src/lib-headless.ts`'s `createHeadlessProof` records the write of each assembly it builds with the options it was built with (`registerAssembly`), with a comment naming the module.
    `src/lib.ts` sets `parserCtx` to that module's `assemblyParse` of its engine with soft breaks `'inline'` in place of its own closure, its `installCreationGate` wraps the parse through the module's `guardedParse`, and its handle's new `markdownAssembly` answers the module's `markdownAssemblyOf` for what `parserCtx` and `serializerCtx` hold: an identity a browser check reads (`packages/dispatch/e2e/one-markdown-engine.e2e.ts`), through which no parse or write is reached.
    It re-exports the module's `MarkdownAssembly`.

92. `src/block-schema.ts`'s `directiveAttrs` refuses a parsed attribute name holding whitespace as a malformed directive, and names every undeclared attribute at once, sorted, rather than the first one in object-key order.

93. A record-mark span of a kind the schema carries no mark for reads as raw HTML, through legion's own `./unknown-mark-spans`, whose two steps the parse list (59) runs around the two record-mark readers.
    `src/dispatch-marks.ts` exports `parseAttributes`, so that module reads a span's kind with that reader's own attribute parse.
    `src/lib-headless.ts`'s comments on `parseMarkdown` and `parseSyntax` say such a span reads as raw HTML, and that a refusal of the build alone does not reach `parseSyntax`.

94. The stored-text display's block-HTML line-feed trim.
    `src/lib-headless.ts` reads `displayHTML` per call from `EngineReadOptions` (`ReadPolicy` and `buildProcessor`) and passes it to the one parse list (59), without adding an assembly.
    The server sets it only for `DisplayLatest` and `DisplayVersion`; `DisplayBody`, non-display `readOnly`/`live` callers and the live editor leave it unset.
    The HTML block drawing of `./html-blocks` leaves terminal `\n` characters out of those atoms without changing the tokenizer or its source positions.

95. The server display's independent top-level-span fallback.
    `src/lib-headless.ts` forwards the per-call `EngineReadOptions.displayMisplaced` to the parse list and keys its processors and parsers by it, without adding an assembly.
    Only the server's Latest, Version and Body callers enable it. Browser live/read-only imports and `drawnRead` retain their policies.
    Native parsed blocks retain the spans before drawing and reference resolution removes definitions; after a misplaced typed block or refused link definition, the engine host rereads every top-level span through the same assembly with one shared element budget.
    An independently refused span is shown as its original literal lines. Neighbouring spans lose the link and footnote context outside their own source, as the established server display does.
    Its source-fact translation moves source positions only; fence widths, flags, compressed-run counts/steps/columns and value-lead columns keep their own units.
    The private compressed container record follows the native node's data through drawing, so those facts need not expand into one array entry per line and ancestor.
    `src/display-read.ts` owns that span and literal-line recovery for both the host and headless callers.
    With per-call `displayMisplaced`, `src/lib-headless.ts` catches the misplaced-block signal, rereads spans through its same raw parse and builds the recovered document with `documentFromJSON`.
    A span whose transformed syntax root has no child adds no block; an authored empty paragraph stays.
    Its `displayRecovery: false` assembly option leaves that signal to the host, whose existing source tracing and element budget call the same shared policy.
    Calls without `displayMisplaced`, including browser live and read-only imports, keep their raw reading.

96. Plain text holding a web address or an email stays plain, through legion's own `./plain-addresses`.
    `src/lib-headless.ts`'s `serializeProcessor` uses the module's `remarkPlainAddresses` last, right after `remarkWholeCharacterReferences` (85), with a comment naming the module, and the live editor writes through that writer (86).
    Where a paragraph, heading or table cell holds plain text a GFM literal autolink could read, it reads the whole writing back through the engine's own syntax reader, and writes an empty link (`./empty-links`, which kind 84's mark handlers write too) inside each literal the textblock does not hold as a link, which the document drops.
    `./without-empty-texts` exports `textblocksOf` and `withReplaced` for it.

97. `src/lib.ts` installs `wholeTextInputPlugin` from `./whole-text-input`.

96. The shared constructor body lives in `src/headless-engine.ts`, moved from `src/lib-headless.ts`, with its read-policy and mark-counting helpers.
    The core keeps the constructor's schema, processors, parser and serializer, and requires a two-valued caller argument on its write.
    The link handler receives that write's caller, which varies only the directive-colon precaution in bracketed-link labels and destinations; the image-alt writer receives it too (98).
    `src/lib-headless.ts` retains its public types, signatures and exports, delegates construction to the core, binds browser writes and registers that bound write's assembly identity.
    Its `milkdownMarkOpens` delegates to the moved counter.
    `src/engine-host.ts` uses the same core and supplies server on its two write calls.
    Kinds above that name the constructor body, its helpers or its serializer in `src/lib-headless.ts` apply to their moved definitions in `src/headless-engine.ts`; public types and facade registration stay in `src/lib-headless.ts`.

98. A server write keeps an image's alt label as the server wrote it before the one engine, through legion's own `./image-alt`.
    `src/headless-engine.ts` builds `imageAltWriter` for the engine's own syntax reader and the write's caller, spreads its `handlers`, an `image` handler, into the serializer's handlers right after `autolinkHandlers`, and installs its `remarkImageAlts` right after `remarkWholeCharacterReferences` (85), before `remarkPlainAddresses` (96), each with a comment naming the module.
    A browser write writes each image with upstream's image handler, and the wrapper compiles the tree once, as before.
    In a server write, the label takes only the escapes of `]`, a line ending, a table cell's `|` and `~` where its textblock, written alone with those labels and with them escaped, reads back the same, and the whole writing then reads each such textblock as the escaped one read; elsewhere the label stays escaped.

## The two micromark copies

`src/directive-factories.ts` and `src/html-flow.ts` have no counterpart in the fork.
Each function of `src/directive-factories.ts` differs from its source in micromark-extension-directive 4.0.0 (its snapshots under `copies/sources/micromark-extension-directive-4.0.0/`) by the join, the type annotations and casts, the order of its imports (33) and the marks around `valueUnquoted` (64) alone.
`src/html-flow.ts` differs from micromark-core-commonmark 2.0.3's `dev/lib/html-flow.js` (`copies/sources/micromark-core-commonmark-2.0.3/`) by the construct's name, the one line in `tagName` its notice quotes and the comment above that line, the later-slash rule of a complete tag's unquoted attribute value its notice describes, the import of `blankLine` from the package rather than a copy of it, the type annotations, and the order of its imports (33) alone.
The later-slash rule is one line removed from `completeAttributeValueUnquoted`'s list of characters that end a value, `code === codes.slash ||`, and three lines added to `completeAttributeValueBefore` with a comment of three lines above them: a `/` that opens the value goes where that list sent it, so a value that opens with `/` reads as upstream reads it, and only a later `/` stays in the value, as CommonMark 0.31.2 reads it and as the pinned inline construct reads it (`docs/upstream.md`).
Both sources are the files the packages published, before the repository's patches: `patches/micromark-core-commonmark@2.0.3.patch` changes neither.

## The copies check

`copies/` holds what the check reads, and no other tool reads it: Biome skips it (`biome.json`'s `files.includes`), as Knip does (`knip.jsonc`), and `.gitattributes` gives it the `vendored` class.
`copies/manifest.json` names each of the 23 copies, its source package and the revision of that source, the snapshot of each of its source files with that snapshot's sha256, and its record.
`copies/sources/` holds each source file byte for byte at its revision, beside its package's license: the fork's 21 files and `LICENSE` at commit 24a5fc94 (`copies/sources/proof-sdk-24a5fc94/`), and the micromark files as each package published them (`copies/sources/micromark-core-commonmark-2.0.3/`, `copies/sources/micromark-extension-directive-4.0.0/`).
Each snapshot is named as its source file with `.txt` after it, and the manifest's `snapshotPath` names it so, while its `upstreamPath` is the file's path in its package: `bun test src/tests tests`, the package's `test` script, reads each argument as a part of a path, so it ran each `*.test.ts` snapshot under `copies/sources/proof-sdk-24a5fc94/src/tests/` as a suite of its own while the snapshots kept their own names.
`copies/diffs/` holds each copy's record, at the copy's path with `.patch` after it: three header lines, `# copy:`, `# source:` and `# revision:`, then the unified diff from the formatted source to the formatted copy, with three lines of context and path lines that name the copy.
The source of `src/directive-factories.ts` is its three files joined in the manifest's order, each after the manifest's `joinHeader`, a comment naming that file.

`bun run check:copies`, in `packages/proof-editor`, prints a line for each copy that names its source package, revision, source files and record, then how many copies it checked.
It fails, naming the copy, where the copy or one of its snapshots is missing, a snapshot is not the bytes whose sha256 the manifest pins, the record's header names another copy, source or revision than the manifest, or the diff of the copy is not the one its record holds, and then it says where the two part.
It fails too where the manifest names no copy (`UNKNOWN: checked 0 copies`), or one copy twice.
It formats both sides with the repository's own Biome (`node_modules/.bin/biome`) and the root `biome.json`, each as the copy's path, and diffs them with `git diff --no-index`: it fetches nothing and reads no installed package's source, so a patch of a dependency changes no source.
CI's `dispatch-ui` job runs it on each change to `packages/proof-editor` or `biome.json`, in its step `Check proof editor copies`.

After an edit of a copy, of a kind above, run `bun run check:copies --update` in `packages/proof-editor`: it rewrites the diff of each record whose copy changed, keeps the record's header lines, and refuses a record whose header does not match the manifest.
The rewritten hunks are part of the change, for its review to read against the kinds above; a hunk of no kind above is a new kind, added to this page in the same change.

To hold a copy to a new revision of its source, put that revision's bytes in the copy's snapshots, and write the revision into its manifest entry and into the `# revision:` line of its record; then run `bun run check:copies --init`, which writes each snapshot's sha256 into the manifest, and then `bun run check:copies --update`.
A new copy is an entry of the manifest and its snapshots, whose sha256 and record the same two commands write.
