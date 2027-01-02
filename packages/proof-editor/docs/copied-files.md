# Edits allowed in a copied file

A file under `src/` is a copy when the `sjawhar/proof-sdk` fork's commit 24a5fc94915cda5704897c497af6312c140db40d holds it at the same path; `src/directive-factories.ts` and `src/html-flow.ts` are copies from micromark, `src/editor/schema/headless-schemas.ts` copies Milkdown's presets, and `src/editor/schema/proof-marks.ts`, `src/editor/schema/frontmatter.ts` and `src/editor/schema/code-block-ext.ts` copy the pinned tarball (all below); the rest are legion's own.
That commit stays the audit source when the upstream pin (`docs/upstream.md`) moves.
The copies keep their MIT license (`LICENSE`), as do the declarations the upstream tarball packs beside the fork's sources; legion's own files, `scripts/` and `tests/` are Apache-2.0.

A file copied from the fork differs from its counterpart only by the kinds of edit below, and by no others.
Biome formats, lints and organizes the copies as it does every file of `src/`.

1. The import specifiers of upstream modules.

2. `bun test` registration in the copied suites: `src/tests/harness.ts` replaces each file's own `test()` tally and its `process.exit` tail.

3. `src/tests/headless-no-dom.test.ts` imports `../lib-headless.js` in place of the fork's built `dist/headless.js`; its banner, the comment beside that import and the case's name follow.

4. `src/editor/schema/block-ids.ts` names the nodes that carry a block id (`BLOCK_ID_NODES`), which `./block-ids-plugin.ts` extends for the live editor and `src/proof-schema.ts` for the headless engine, in place of extending the code-block, frontmatter and preset schemas itself, and reads `withDomAttributes` from `./dom-attributes`.

5. `src/editor/schema/block-ids.ts`'s default id generator is `uuidV4` from `@legion/contracts/ids`, in place of `crypto.randomUUID`.

6. The copy-attributes fix in `src/block-schema.ts` and `src/tests/block-schema.test.ts`: `typedBlockSpec` moved out of `blockSchemaPlugins`'s `$nodeSchema` callback and exported, `attributeText` lifted out of `markdownAttrs`, the new `domAttributeName`, `domAttrs` and `parsedDomAttrs`, the parse rule's `getAttrs` and `contentElement`, the `withDomAttributes` wrapper on `toDOM`, and the suite's cases for all of it.

7. `src/lib.ts` installs its peer cursors through `collabCursorPlugin` from `./collab-cursor-plugin` instead of calling `yCursorPlugin` itself.
    It builds the editor a batch of top-level blocks at a time through `./progressive-build`: `constructProofEditor` builds it hidden and empty, its construction's `bind` fills it, `createProofEditor` runs the two back to back, and the options and handle members that build needs (`beforeBuild`, `betweenBatches`, `onBatch`, `reveal`) are new; `beforeBuild` runs once the handle exists, and one that throws ends the editor through `handle.destroy`, as a build that fails does; the peer cursors go in a task of their own once the binding has adopted the build.
    Right after the view exists it puts the editable in the box of `./view-container` (`keepTheEditableInItsBox`), so a change of the plugin set leaves the editable, and the reader's focus, where they are.

8. `src/lib.ts` installs `trailingNewlineInputPlugin` from `./trailing-newline-input`, with a comment naming the typing it takes from the browser.

9. `src/lib.ts` installs `recordMarkHistoryPlugin` from `./record-mark-history`.

10. `src/lib.ts` routes `removeMark` and the new `retypeMark` through `./record-mark-retype`.

11. `src/lib.ts` installs `editorHighlightsPlugin`, routes `setActiveMarks`, `setActiveBlocks`, the pulses of `focusMark` and `focusBlock`, and the handle's new `setBlockMarks` through `./editor-highlights`, and re-exports `BlockMark` from `./display-decorations`.

12. `src/lib.ts` installs `editorChangeDecorationsPlugin`, routes the handle's new `setChangeDecorations` through `./editor-change-decorations`, and re-exports `ChangeDecorations`, `TextDecoration` and `BlockWidget` from `./display-decorations`.

13. `src/lib.ts` installs `referenceDecorationsPlugin`, routes the handle's new `setReferences` through `./reference-decorations`, and re-exports its `EditorReferences`, `ReferenceCandidate` and `ReferenceTarget`; `src/lib.css` holds the rules that draw a reference's title on one line, cut with an ellipsis, and hide the stored text under it.

14. `src/dispatch-marks.ts`'s `dispatchAsk` schema declares `excludes: ''`, so two readers' asks may cover the same text, and the parse runner closes its own span of nested asks, not every open ask.

15. `src/dispatch-mark-events.ts` reads the mark a click or a hover names from `./record-mark-target` instead of taking the innermost mark span.

16. `src/dispatch-action-bar.ts`'s Comment, Suggest and Ask buttons and its exported `commentOnSelection` take one path, `ActionBarController.act`, which marks nothing for an empty or stale range or a read-only view, and `src/lib.ts` exposes `commentOnSelection` on the handle.
    `act`, `positionBar` and `lastRange` take a list of ranges (`TextRanges` from `./selected-text`, legion's own), which `selectedText` reads: one for each selected table cell that holds a word, or the selection's own.
    `runAction` writes each mark with `createRecordMark` and takes a refused one off with `removeRecordMark`, both from `./record-mark-retype`, since upstream's `deleteMark` does not see a comment with an empty body; `src/dispatch-marks.ts`'s `markText`, which `createAskMark` calls too, puts one mark on every range in one transaction, since the server reads a mark from the first update that holds it.
    The bar hides Suggest, and `act` refuses it, for two or more selected cells.
    `src/dispatch-marks.ts`'s `MarkAction` and the handle's `remarkMark` and `focusComment` in `src/lib.ts` take `"apart"` as a placement, for a quote of more than one table cell, and `focusComment` goes to the first of a mark's ranges.
    `src/lib.css` draws the background of a selected table cell (`.selectedCell`), and none for the browser's own selection in it, so that every selected cell looks the same.
    `src/tests/dispatch-action-bar-position.test.ts` passes `positionBar` a list, and has a case for the box over several ranges.

17. Comments on a read-only document.
    `src/lib.ts`'s `readOnly` option and `setReadOnly` give way to the `access` option and `setAccess` (`'edit' | 'comment' | 'read'`), which make the view editable for `'edit'` alone and hand the mode to the bar's own `setAccess`.
    The bar hides itself on a read-only view unless its access is `'comment'` and the selection holds text, and then offers Comment alone, which writes no mark and reports a `quote-comment` action with the selection's range.
    Where text that is not selected stands between the selected cells, it reports nothing and says why in the bar, through `createCellsApartNotice` from `./cells-apart-notice`, legion's own, until the selection changes; `src/lib.css` sets the width of that sentence.
    The bar's touch focus loss (`editorLostFocus`) hides it on an editable view alone.
    `src/dispatch-marks.ts`'s `MarkAction` carries the `quote-comment` kind.
    `src/tests/dispatch-action-bar-position.test.ts`'s view double declares `editable: true`, its element double declares `hidden`, and it has a case for a touch view that turns read-only with comment access after losing focus.

18. `src/block-schema.ts` exports `typedBlockRefusal`, the refusal `visit` throws, and `src/lib-headless.ts`'s `readOnly` option reads typed blocks through `remarkReadOnlyDirectives` from `./read-only-directives` in place of `remarkTypedBlocks`, as the `'readOnly'` mode of the parse list's typed-block step (59).

19. `src/lib-headless.ts` takes `renderBlock` and passes it through `createProofSchema` to `typedBlockSpecs`, as `src/lib.ts` passes it to `blockSchemaPlugins`, and re-exports `HostBlockRenderer`, with the case in `src/tests/block-schema.test.ts` that a host drawing keeps the block's copy attributes.

20. `src/block-schema.ts`'s `remarkTypedBlocks` reads its source through `markdownSource` from `./typed-block-drawing`, and `src/lib-headless.ts`'s default mode runs `remarkUnfitTypedBlocks` after `remarkTypedBlocks`, as the `'strict'` mode of the parse list's typed-block step (59).

21. Asks whose content breaks the ask's rule.
    `src/lib.ts` installs no `typedBlockRemarkPlugin`: its typed-block step is `remarkLiveTypedBlocks` from `./read-only-directives`, the `'live'` mode of the parse list's typed-block step (59), after the mark plugins.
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
    In `src/block-schema.ts`: `BlockAttributeKind` gains `block[]`, `BlockAttributeSchema` gains `targets`, `validateBlockSchema` refuses `targets` on any other kind and a `parent` (`PARENT_ATTRIBUTE`, imported from `@legion/contracts/dispatch-block-ref`) that is no `block[]` attribute, and `parseAttribute`'s `block[]` case calls `parseBlockPointers` and `attributeText`, with its one conditional expression written as statements, joining the pointers with one space.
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
    `src/lib.ts`'s `proofMarks` option (true by default): set to `false`, the editor installs neither `authoredTrackerPlugin` nor `dispatchActionBarPlugin`.
    So it offers no Comment, Suggest or Ask on a selection and writes no mark from one, records no authorship on what a person types, and its `commentOnSelection` answers false; `CreateProofEditorOptions` and `commentOnSelection`'s comment say so.
    Dispatch sets it for a priority's description, which it saves as markdown; `tests/proof-marks.test.ts` holds both settings.

29. A bare `dispatch://` address is read whole by the headless engine and by the live editor's paste and `setMarkdown`: `remarkKeepAddressesWhole` from `./whole-addresses` runs right after remark-gfm, as a plugin of the parse list that both copies register (59).

30. Annotations, casts and assertions that make a file type-check, each of which erases before runtime.

31. `src/lib.ts` imports `linkSchema` from `@milkdown/preset-commonmark` and uses it right before `commonmark`, with a comment saying why, and `src/lib-headless.ts` gets the same `link`-first mark order through `createProofSchema` (`./proof-schema.ts`), so `link` is the schemas' first mark and a link whose words hold a mark is drawn as one anchor that holds them.

32. `src/lib-headless.ts`'s markdown writer (`serializeProcessor`) installs `remarkWithoutEmptyTexts` from `./without-empty-texts` after `remarkStringify`, with a comment saying why, so the headless engine writes a link that opens a marked run back as the same words.

33. The order of each file's `import` and `export … from` declarations, of the names each one lists, and the blank lines between them, as Biome's assist (`organizeImports`) sets it.

34. `src/lib-remark-directive-plugin.ts` writes each of its three `(data.X ??= []).push(…)` as `if (!data.X) data.X = [];` and then `data.X.push(…)`, as Biome's `lint/suspicious/noAssignInExpressions` asks.

35. `src/lib.css` keeps both `white-space` declarations of `.milkdown .editor.ProseMirror`, `pre-wrap` being the fallback of a browser without `break-spaces`, under a `biome-ignore lint/suspicious/noDuplicateProperties` comment that says so.

36. `src/tests/block-ids.test.ts` writes the body of each `forEach` callback in braces, so that it returns nothing, as Biome's `lint/suspicious/useIterableCallbackReturn` asks.

37. `src/lib-remark-frontmatter-plugin.ts`'s `libraryRemarkFrontmatterPlugin` carries no `MilkdownPlugin` annotation, and that type's import from `@milkdown/ctx` is gone: `$remark` answers a pair, its options' context and its plugin, which is no one `MilkdownPlugin`, so the file type-checks without it.

38. Soft breaks read as lines.
    `src/dispatch-soft-breaks.ts` adds `remarkSoftBreakAsLine`, which splits a text node at each soft break around a `break` node (`splitSoftBreaks`).
    `src/lib-headless.ts`'s `parseMarkdown` takes a `softBreaks` policy (`SoftBreaks`, `'space'` by default), whose `'line'` installs it through the parse list's soft-break step (59), with a parser built for each policy (`buildParser`).
    `src/tests/soft-break-import.test.ts` has the case for `'line'`.

39. A reference-style link reads as the inline link its definition gives: `remark-inline-links` runs after `remarkHtmlBlockParagraphs` in `src/lib-headless.ts`'s parse, as a plugin of the parse list that `src/lib.ts` registers too (59), in place of the commonmark preset's own registration of it.

40. Raw HTML.
    `remarkStrictHtmlFlow` after the directive plugin and `remarkHtmlBlockParagraphs` after the mark plugins, both from `./html-blocks`, run in `src/lib.ts`'s parse and in `src/lib-headless.ts`'s, as plugins of the parse list (59): a complete HTML tag opens no block while it interrupts (`src/html-flow.ts`), and a block of HTML reads as a paragraph of its characters.
    `src/lib-headless.ts`'s `parseMarkdown` takes a `rawHtml` policy (`RawHtml`, `'refuse'` by default), whose `'text'` installs `remarkRawHtmlAsText` from `./raw-html` through the parse list's raw-HTML step (59), so an HTML comment draws as nothing.

41. Marks on inline leaves, and links inside links.
    Each document that `src/lib-headless.ts`'s `parseMarkdown` answers, and each that `src/lib.ts`'s `parserCtx`, `setMarkdown` and `setDocumentJSON` read, goes through `withoutLeafMarks` from `./editor/schema/leaf-marks`, so no inline leaf carries a mark.
    `remarkHoistNestedLinks` from `./nested-links` runs in `src/lib-headless.ts`'s parse and in `src/lib.ts`'s, as a plugin of the parse list (59), so a link inside a link label stands beside the runs around it.

42. A refused parse leaves no broken parser behind: `src/lib.ts`'s `installSelfHealingParser` puts a parse in `parserCtx` that builds its `ParserState` again after one throws, and `src/lib-headless.ts`'s `parseMarkdown` drops the parser of a policy whose parse threw; the doc comments of both say why.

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
    In `src/block-schema.ts`: the `ask` attribute kind, read through `assertScalarReference` from `./block-pointers` (item 78); a type's `parents`, which `validateBlockSchema` checks, and which put the type in no node group but after the content of each parent it names (`admittedAfterContent`, `typedBlockContent`, `TypedBlockSpecContext`); an attribute whose `markdown` is false, which markdown neither carries nor sets; a server attribute, which holds no default (`writtenDefault`); and a paste of a typed block naming something of another issue than the document's, which is not read as that block (`otherIssueRefusal`, and `typedBlockSpecs`' `documentRef`).
    In `src/typed-block-commands.ts`: `validateValue`'s `ask` case, `dispatchUnlessRefused`'s `otherIssueRefusal`, and a block menu that offers no type naming parents.
    In `src/lib.ts`: the comment on `documentRef` naming `otherIssueRefusal`, and the pass of `documentRef` to `blockSchemaPlugins`.
    In the suites: `src/tests/block-schema.test.ts`'s cases for the ask attribute, the attribute markdown never carries, the reading, the ask or decision holding readings, and the refusal of another issue; and `src/tests/typed-block-commands.test.ts`'s insert case, whose ask holds no `state`.

54. `src/block-schema.ts` re-exports the `BlockSchema` types from `@legion/contracts` in place of declaring them, with a comment saying why.

55. `src/lib-remark-directive-plugin.ts` calls `boundBlockNesting()` from `./block-nesting` as it loads, and its comments say why.

56. `src/lib.ts` re-exports no `setBlockIdGenerator`, and `src/editor/schema/block-ids.ts`'s comment on it names this package's tests as its callers: no fixture generator of this repository calls it.

57. `src/tests/typed-block-commands.test.ts`'s case that `retypeBlock` leaves a block whose body the typed block's content rule refuses as it is (21's `retype`).

58. `src/lib.ts` installs `clipboardPastePlugin` from `./clipboard-paste`, the paste behaviour a patch of `@milkdown/plugin-clipboard` used to hold, right before `gfm`, with a comment saying why: its paste handler answers before the gfm preset's table plugins and Milkdown's clipboard plugin.

59. One list of remark plugins.
    `src/lib.ts` and `src/lib-headless.ts` register every remark plugin of their parse from the one list of `./remark-plugins`, legion's own, in its order, so the live editor and the headless engine read a body alike, and import none of the plugins the list registers.
    `src/lib.ts` uses `commonmark` and `gfm` without the remark plugins Milkdown registers in them, each `$remark` whole, its options' context with it, so the paragraph's writer writes an empty paragraph and an empty cell as the headless engine writes them (`PRESET_REMARK_PLUGINS`, `commonmarkPreset` and `gfmPreset`), registers `milkdownRemarkPlugins` once, right after `gfm`, in place of its `$remark` plugins (`remarkProofMarksPlugin`, whose import from `proof-sdk-upstream` is gone, `remarkDispatchMarksPlugin`, `libraryRemarkFrontmatterPlugin`, `libraryRemarkDirectivePlugin` and the typed-block step), with the soft-break step's `'inline'` mode, which reads a soft break as the commonmark preset's `remarkLineBreak` did, and parses in `setMarkdown` through a processor of its own from `applyParseRemarkPlugins` over `unified().use(remarkParse)` in place of a copy of `remarkCtx` with `remarkSoftBreakAsSpace`, each with a comment saying why.
    `src/lib-headless.ts`'s `buildParser` registers the list through `applyParseRemarkPlugins` in place of its chain of `.use(...)` calls and its policy branches, and its `serializeProcessor` registers the list's syntax extensions through `applySerializerRemarkPlugins`, in the list's order, in place of remark-gfm, remark-frontmatter and `remarkContainerDirectives`, each with a comment saying why.
    `src/dispatch-soft-breaks.ts`'s comment on `isSoftBreak` says that the one list's soft-break step is either that transform or `remarkLineBreak`'s reading (`'inline'`), never both, so where the transform runs a soft break is a line ending in a text node.
    `src/lib-remark-directive-plugin.ts` drops `libraryRemarkDirectivePlugin` and its `$remark` import, and `src/dispatch-marks.ts` drops `remarkDispatchMarksPlugin` and the `$remark` of its import from `@milkdown/kit/utils`: the list registers the plugins the two wrapped, `remarkContainerDirectives` and `remarkDispatchMarks`, and nothing reads either wrapper.
    `src/lib-remark-frontmatter-plugin.ts` keeps `libraryRemarkFrontmatterPlugin`, which nothing registers either, so that the file stays one of the 23 copies.

60. A load repairs no table.
    `src/lib.ts` puts `proofTableEditingPlugin` from `./table-editing`, legion's own, in `gfm`'s place of `tableEditingPlugin`, and its `setMarkdown` and `setDocumentJSON` load their document through `./document-load` (90), which sets that module's `DOCUMENT_LOAD_META` on the transaction that loads it: prosemirror-tables' `fixTables` waits for a table's first edit.

61. `src/lib.ts` calls `configureListTab` from `./list-tab` beside `configureDispatchLinks` to remove only Tab and Shift-Tab from the commonmark preset's `listItemKeymap`, and installs `listTabPlugin` and then `tabStaysPlugin` from `./tab-stays` after the reference picker.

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
    `src/lib.css` positions the editor menu, its gutter buttons and the link address box (`.proof-link-box`) and the line that says how to leave the text (`.proof-tab-stays`), and keeps the touch spacing of the menu rows and of the link address box; the controls and the frames of both take their look from `@legion/design/dom` (97).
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
    `focusMark` and `focusBlock` take a new options argument, `{ reveal?: boolean }`, true by default; with `reveal: false` they call no `revealFoldsAt`, and both scroll to their element's fold anchor (`foldAnchor`) in place of the element, or to the table frame that 105 names, so a host's refocus leaves a fold the reader closed again closed and scrolls to that fold.
    They answer a `boolean` in place of `void`: false where they find no element, at the early return they already had, and true after the pulse, so a host can tell a refocus that first finds its target, which reveals, from one that follows a focus that found it, which does not; their doc comments on the handle say so.
    `src/lib.css` imports `./outliner.css`.
    `src/dispatch-action-bar.ts`'s `getAnchorBox` measures each end of the selection through `coordsOutsideFolds` from `./outliner-folds` in place of `view.coordsAtPos`, so an end a fold hides is measured at its fold and the read lays out none of what the fold hides, and `src/tests/dispatch-action-bar-position.test.ts`'s view doubles declare the `domAtPos` that function reads.

68. `src/lib.ts` installs `writtenListItemSchema` from `./milkdown-plugins`, which applies `./empty-list-paragraph`'s `writtenListItem` to the gfm preset's list item, right after the block-id plugins, and `src/lib-headless.ts` gets the same spec right after the block-id specs through `createProofSchema` (`./proof-schema.ts`).
    `writtenListItemSchema` keeps block ids, writes a list item as the preset does, and then changes the written item, whose inner lists are final by then, so that its text reads back as the same item.
    Of the empty paragraphs that open an item that is not a task it keeps one at most, and none before a paragraph: an item may begin with one blank line only, so after a bare marker that paragraph would read back outside the item.
    Where an item opens with an empty paragraph, it takes that paragraph out if the next block's first line belongs on the item's marker line, as the Go renderer writes it.
    In a spread item that is not a task it does so before every block; where that block is a list, the first item of the list also gives up its empty paragraph, and so on down, so `- - > a` stays on one line.
    Every other empty paragraph stays and is written as the blank lines that the Go renderer leaves for it: nothing else in the text says that it was there, and in a quote those lines also decide whether the list above reads back spread.
    In an item that is not spread it does so for a heading of any level, and for a sublist only where that line can interrupt a paragraph: the sublist is a bullet list or an ordered list starting at 1, and the first line of its first item holds more than list markers.
    A task keeps its empty first paragraph, which is written as an empty link, `- [ ] []()`: a checkbox with nothing after it on its line reads back as words or is lost, and that link reads back as a checkbox and an empty paragraph.
    Otherwise remark would write the empty paragraph as nothing, which leaves the marker alone on its line, and put a blank line after it.
    CommonMark lets an item begin with at most one blank line, and the bare marker's line is that one, so the blank line after it ends the item at its marker and the block reads back outside it.
    In an item that is not spread, and in a typed block or a footnote definition of such an item, a list right below a paragraph with words opens its first item in the same way, where its first line can then interrupt that paragraph, so `- a` over `- > q` needs no blank line, which would make the item read back spread.
    The same holds for a list at the start of a quote or a footnote definition there, such as the last one of `- a` over `- > - ***`: the reader takes a bare marker for words wherever it stands on the line right below that paragraph.
    Below a quote or another list a bare marker starts a list, so there it stays.
    In an item that is not spread it writes an empty typed block as its two fences on following lines, also inside a footnote definition or another typed block of the item, because a blank line there makes the item read back spread; everywhere else an empty typed block keeps the blank line that remark writes for its empty paragraph.
    A question whose first block is its list of options holds the same empty paragraph above that list, and is written the same way.
    For the same reason it writes the blocks of a typed block or a footnote definition of such an item on following lines; a blank line stays only between two blocks that would otherwise read as one, such as a quote and the paragraph after it, which no Markdown without the blank line gives.
    Below a list it keeps the blank line that remark writes wherever the reader gives that line to an item or a list that is spread already, or to nothing (`keepsBlankLineBelow`).
    The reader looks at the last innermost item of that list, and gives the line:
    in a footnote definition, to that item where a quote, a footnote definition or a list comes next, and to nothing where another block comes next inside a quote;
    in a typed block inside a footnote definition, to that item;
    in any other typed block inside a quote, to the list of that item, or to nothing where that item ends in a quote;
    everywhere else, to the item around the footnote definition or the typed block, so there it writes none.
    A paragraph that is an HTML comment needs no blank line on either side in an item that is not spread, because a comment ends with the line that closes it; behind a task's box it is part of the words, and needs one.
    In a spread item whose only block is a typed block, or a footnote definition that holds only one, it ends that typed block with an empty `html` node where nothing in it writes a blank line, and the `join` rule `blankLineJoin` turns that node into one blank line before the closing fence, as the Go renderer writes it: without it the item holds no blank line and reads back as not spread.
    Both files also give their markdown writer that module's `listHandlers` beside their other `handlers`.
    Its `list` handler takes the place of remark's and chooses the same bullets, but for two cases that remark does not see: bullets on one line that would read as a rule, such as `- - -` where a list before gave all three the sign `-`, and a list that would take the sign of the list before it, with nothing or only empty paragraphs between them, and read as more of that list.
    Its `listItem` handler counts no item past 999999999, the largest list number that Markdown takes: an item after that one repeats it, and a larger number would read back as words.
    Both files also give their markdown writer that module's `join` rules, `listSpacingJoins`: `src/lib.ts` in `remarkStringifyOptionsCtx`, `src/lib-headless.ts` in `serializeProcessor`'s remark-stringify options.
    The first of them, `nonInterruptingBlockJoin`, writes one blank line after a paragraph that holds text, in a list item and in a typed block or a footnote definition of an item that is not spread, when the first line of the next block cannot interrupt that paragraph.
    Only a list, also one that starts a quote or a footnote definition, can fail to do so: an ordered list starting at a number other than 1, a list whose first item opens with such a list on its marker's line, or a list whose first item still opens with an empty paragraph.
    The block above must be that paragraph itself, not a list or a quote that ends in one, which the Go renderer's `blockEndsInParagraph` also takes.
    The blank line makes the sublist read back as a list and not as more of the paragraph.
    Where the next block is a quote that starts with such a list, in an item that is not spread or in a typed block or a footnote definition of one, a blank line before the quote would make the item read back spread.
    There the quote starts with a line that holds its `>` alone: it gets an empty `html` node before the list, which `blankLineJoin` writes as that line.
    `emptyItemJoin` writes no blank line between an item that holds nothing and the next one, where their list stands inside another item and in no footnote definition: the server refuses that line, because goldmark, its Markdown parser, ends the outer item there.
    It does so only in a quote or where another item of the list, not the last, keeps the spacing; where none does, the list would read back as not spread, and the Go renderer writes the line too.

69. `src/lib.ts` installs `codeHighlightingPlugin` from `./code-highlighting-plugin`, passes the host's optional `highlightCode`, and re-exports only the `CodeHighlighter` and `CodeToken` types from `./code-highlighting`.
    It colours code with view decorations, without changing document nodes.
    `src/lib.css` replaces the unused Prism token rules with the foreground-only `.proof-code-token` rule.
    Dispatch owns the language table, Shiki worker, request queue and read-only styles.

70. `src/lib.ts` installs `authoredTrackerPlugin` from `./authored-tracker`, legion's own, in place of upstream's.
    It marks only the text a keystroke left in the document, mapped through that keystroke's transactions, so a block's marker that an input rule takes on an empty line (`## `, three backticks and a space, `> `) puts no authorship mark on the next block.
    It also marks, as typed, the current text of a one-line composition begun over a selection, where a read of that composition leaves it at the selection's mapped start, and the full text of a one-line `insertText` over a selection inside one text block where the browser's edit leaves it, so letters the input shares with the selected text carry the mark too; it stops following a composition at a line break, a restart or any other change of the document.

71. `src/lib.ts` installs `caretThroughTheirChangesPlugin` from `./caret-through-their-changes`.

72. `src/lib.ts` installs `caretBeforeInputPlugin` from `./caret-before-input`, and right after it `caretOnFocusPlugin` from `./caret-on-focus`.
    Behind them it installs `breakBeforeTheLastKeymap` from `./break-before-the-last`.

73. `src/dispatch-action-bar.ts` offers Define beside Comment, Suggest and Ask where the host passes `onDefine`, on every access and only for a selection that holds text: it writes no mark, calls `onDefine` through `ActionBarController.act` and keeps the bar hidden over that selection until it changes, while on a view only read its `mousedown` listener on the editable takes a press inside that selection as a press on words (`pressOnDefinedWords` from `./define-press`); `positionBar` keeps the bar inside the editor's own column where it fits there; and its exported `defineSelection`, which `src/lib.ts` exposes on the handle beside its `onDefine` option, reads the page's selection first (`selectionToDefine` from `./define-press`) and takes the same path, with `tests/define-selection.test.ts` holding both.

74. `src/lib.ts` and `src/lib-headless.ts` import `hardBreakHandlers` from `./hard-break-before-html` and spread it in their markdown writer's `handlers`, as its `root`, `break` and `html` handlers, beside `proofMark` and `dispatchMark`, with a comment naming the module: `src/lib.ts` in `remarkStringifyOptionsCtx`, `src/lib-headless.ts` in `serializeProcessor`'s remark-stringify options.
    In a paragraph outside a table cell, and in a heading of level 1 or 2, which remark writes setext, its lines as a paragraph's, they write a hard break that stands right before inline HTML as the Go renderer writes it: a backslash, a line ending, then the HTML, four spaces past the paragraph's content where either reader opens a block of HTML at the start of the line (micromark, or goldmark's block parser, which Go's reader keeps).
    In a heading of level 3 to 6 and in a table cell, where the default writes a hard break as a space, both handlers write a break before inline HTML, and the HTML, as the defaults do.
    After text that ends in a backslash, where the default writes a hard break with a line ending, they write two spaces in place of its backslash, as the Go renderer writes it.

75. A paragraph's lines, a task item's first paragraph, and source lines.
    `src/block-schema.ts`'s `rejectUnsupportedDirectiveSyntax` calls `firstRefusedParagraphLine` from `./paragraph-lines`, Legion's own module, once, with the tree, the markdown it was given and `unsupportedDirectiveReason`, and with no filter of reasons.
    That function walks the tree in document order and judges each paragraph's lines as the document service reads them, given the nodes around the paragraph, the count of directives around it and whether the paragraph opens with a checkbox.
    It gives the first line it refuses as the message `line <n>: ` then the reason, or nothing.
    n is that line's number in the document's LF view, counted from the line's offset rather than from the tree's line numbers, which the task extension can leave stale.
    Where it gives a message, the copy throws an error with that message.

76. `src/block-schema.ts` exports `unsupportedDirectiveReason`, the refusal of a paragraph line that `rejectUnsupportedDirectiveSyntax` throws, so that the Markdown writer's escape (`./directive-like-lines`, Legion's own) decides which lines a reader refuses through the reader's own grammar, at no directive around a line.

77. The generic `minutes` attribute kind, a whole number of minutes from 1 to `MINUTES_ATTRIBUTE_MAX` wherever the editor sets one, the bound pmdoc holds as `contracts.MinutesAttributeMax`, with its parsers, its numeric validator and its writer in legion's own `src/minutes-attribute.ts`: `parseMinutesAttribute` reads the written value as a base-10 integer, ASCII digits alone or followed by one `m`, then `Number`, as any whole count a document may hold, `parseWrittenMinutesAttribute` reads it as a write sets it, ASCII digits alone and a count `minutesValue` takes, `minutesValue` refuses any value the editor may not set in pmdoc's words, and `minutesText` writes a count a document holds as the plain integer.
    In `src/block-schema.ts`: `parseAttribute` delegates the kind to `parseMinutesAttribute`, or to `parseWrittenMinutesAttribute` for a write's parse (its `written`), the typed-value union admits numbers, `validateBlockSchema` checks numeric defaults through `minutesValue`, and `attributeText` takes the type and attribute names and writes the plain integer through `minutesText`, for both Markdown and DOM output.
    `directiveAttrs` and `typedBlockRefusal` take `written` too, and `directiveAttrs` passes it to `parseAttribute` for an attribute the editor may create, as pmdoc's typedDirectiveRefusal does; `parsedDomAttrs` passes it for every section, which only a paste or a drop brings; the comments of the three say so.
    In `src/lib.ts`: the shared parser's typed-block step is a write's parse (`written: true` on its `'live'` policy, read by `remarkLiveTypedBlocks`), with a comment saying why; `setMarkdown`'s is not, so a load reads the `<n>m` form and any count.
    In `src/typed-block-commands.ts`: `TypedBlockAttributeValue` admits numbers and `validateValue` checks the kind through `minutesValue`.
    `src/tests/block-schema.test.ts` drives a fixture schema through parsing, editing, JSON, Yjs, Markdown and the DOM copy rules, with numeric defaults, an explicit value over a default, and refused values, of which it serializes a whole count outside the bound, one a document may hold, as the plain count.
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
    `src/lib.ts` installs `liveTableCellSchemas` from `./table-cell-alignment` right after `writtenListItemSchema`, with a comment saying why: they replace the block-id plugins' `table_cell` and `table_header` with schemas whose Markdown parser stores `"none"` for a `---` column, where the preset's stores `null`.
    Its `setDocumentJSON` passes the document it rebuilds through that module's `withNullAlignmentsAsNone`, so a cell another reader built with a `null` alignment holds the `"none"` a Markdown load stores, and the comment beside it says so.
    Right after `liveTableCellSchemas` it installs that module's `noneInHeaderCells`, with a comment saying why: a header cell over a body cell a change makes or replaces stores `"none"` too, so an editor of an earlier release, which reads a cell with no alignment as `"left"`, reads the column as this one does.

81. Text under a mark span takes the Markdown writer's own escapes, through legion's own `./proof-mark-writer`.
    `src/lib.ts` and `src/lib-headless.ts` import `proofMarkHandler` from `./proof-mark-writer` in place of the fork's `proof-sdk-upstream/src/formats/remark-proof-marks`, with a comment naming `./proof-mark-writer.ts` above each writer's `proofMark` and `dispatchMark` handlers.
    `src/dispatch-marks.ts` imports `writeSpanMark` and `spanMarkPeek` from `./proof-mark-writer` and the `State` and `Info` types from `mdast-util-to-markdown`; its `dispatchMarkHandler`'s doc comment names `./proof-mark-writer` as the module of the `proofMarkHandler` registered beside it, and the handler names its `state` and `info` parameters with those types, writes an ask through `writeSpanMark` when the writer passes them, with a comment naming `./proof-mark-writer.ts`, and takes `spanMarkPeek` as its `peek`.
    Called without the writer's state, it answers `renderDispatchMarkNode` as before, so the inline renderer's call of the fork's `proofMarkHandler`, which passes no state, still works.
    `src/dispatch-marks.ts` drops the fork's comment above that call, the inline renderer's `proofMark` case, which said a Proof mark inside an ask is written through the fork's `proofMarkHandler`, and that an ask inside a Proof mark loses its span for want of an edit of the fork's own renderer.
    With the writer's state, both are written through `./proof-mark-writer`, whose `proofMarkHandler` drops that span by choice (below), and the case runs only for a call without the writer's state.
    `writeSpanMark` keeps the tags each mark's renderer writes, and writes the mark's children through the writer's own phrasing, so the content under any of Proof's five marks or an ask, its text and each link, code span, emphasis or strong in it, is written as the same content without the span's mark.
    It escapes a trailing backslash that would consume the closing tag's `<`.
    An inner emphasis or strong does not change the character after the span: the writer's own phrasing drops its request to encode the character after it, which follows the closing tag.
    `spanMarkPeek` answers a span's first character, `<`, so the writer does not write a nested span again to peek at it.
    `proofMarkHandler` writes an ask inside a Proof mark as the ask's words alone, without its span, as the fork's inline renderer writes it.

82. The selection bar's frame read.
    `src/dispatch-action-bar.ts` imports `createFrameRead` from legion's own `./frame-read` and schedules one position read in the next animation frame instead of reading coordinates inside each `update`.
    The read takes the current view and range, skips a hidden or destroyed bar or an invalid range, and reuses no coordinates from earlier frames.
    It leaves a touch bar where the host's rules dock it at the foot of the screen, and lifts one that offers Quote reply clear of a flag strip.
    `hideBar` and `destroy` cancel a pending read; the scroll and resize handlers schedule one.
    `src/tests/dispatch-action-bar-position.test.ts` holds and runs the frame callbacks to check coalescing, the current view and range, fresh coordinates, cancellation and invalid ranges.
    Its cancellation row hides the bar by turning the view read-only with `'read'` access, so the range stays valid and a late callback meets the check for a hidden bar.
    Its existing fine-pointer, two-editor selectionchange and mouse-overrides-coarse rows run the frame before reading the position.
    The fine-pointer row's name, "fine-pointer selections still appear immediately above their selection", becomes "fine-pointer selections show immediately and are positioned above their selection in the next frame", since the position now comes in the next frame.

83. `src/lib.ts` takes `scrollerLabels` (`ScrollerLabels`, re-exported from `./scroller-names`), passes it to `mermaidCodeBlockPlugin`, and installs `scrollerNamesPlugin(opts.scrollerLabels)` so overflowing Mermaid previews, code blocks and tables carry the host's accessible names.

84. `src/lib.ts` and `src/lib-headless.ts` import `autolinkHandlers` from `./autolink-address`, legion's own, and spread it in their markdown writer's `handlers` right after `hardBreakHandlers` (74), as its `link` handler, with a comment naming the module: `src/lib.ts` in `remarkStringifyOptionsCtx`, `src/lib-headless.ts` in `serializeProcessor`'s remark-stringify options.
    A link that mdast-util-to-markdown's own handler writes as an autolink is written `<`, its address and `>`, with no backslash escape, since neither reader reads one inside `<…>`.
    In a table cell, one whose address holds `|` is written in upstream's bracketed form, where the pipe is escaped, as the Go renderer writes it.
    Upstream's handler writes every link and decides which are autolinks; each writer's own `text` handler writes the text of every other link.

85. `src/lib.ts` installs `wholeTextInputPlugin` from `./whole-text-input`.

86. `src/lib.ts` installs `linkPreviewsPlugin` from `./link-previews`, passes the host's optional `drawLinkPreview`, and re-exports only the `LinkPreviewDrawer` type from it.
    It draws the host's drawing under a paragraph that holds one link and nothing else as a widget decoration, without changing document nodes.
    Dispatch owns which links it draws (a GitHub line link's lines), the read of them and the drawing's styles.

87. `src/lib.ts` installs `taskFormCommentPlugin` from `./task-form-comment-plugin` right after `taskCheckboxesPlugin`, with a comment saying what it draws, and `src/lib.css` holds the rule that hides the comment it marks (`.dispatch-task-form-comment`) and the rule that draws the mark of a hidden comment the selection covers (`.dispatch-task-form-comment-selected`).
    The plugin marks the comment through a view decoration; the class keeps its element in the line as a box of zero width with its text clipped away, so the browser keeps a caret target on each side as it does beside a comment it draws.
    While a node selection of a hidden comment or a text selection over it covers it whole, the plugin gives its element the second class too, read from the selection alone; that rule's outline, inside an editable view alone (`.ProseMirror[contenteditable="true"]`), draws a mark as wide as a caret in `Highlight`, changes no layout and shows no glyph of the comment, so a person sees what the next key replaces.
    The plugin writes no transaction and handles no input; the document, its Yjs fragment and Markdown keep the comment, and the editor's ordinary input paths handle typing, composition, Enter and Backspace.

88. Marks Go's reader refuses.
    Each document that `src/lib-headless.ts`'s `parseMarkdown` answers, and each that `src/lib.ts`'s `parserCtx`, `setMarkdown` and `setDocumentJSON` read, goes through `withoutRefusedMarks` from `./editor/schema/refused-marks` inside the `withoutLeafMarks` of 41, so no text carries a mark its textblock does not allow or one whose attribute nests more arrays and objects than Go's reader admits; the comments beside each call, and `installSelfHealingParser`'s doc comment, say so.

89. `src/lib.ts` installs `copySelectionPlugin` from `./copy-selection`, the plugin that reads the browser selection before a read-only copy, right after `codeHighlightingPlugin`.

90. A load that no Undo takes back.
    `src/lib.ts`'s `setMarkdown` and `setDocumentJSON` put their document in place through `loadDocument` from `./document-load`, legion's own, which empties both undo histories and keeps the load out of them, in place of dispatching the load themselves.
    `setMarkdown` takes `options` (`DocumentLoadOptions`, imported from the same module), whose `undoable` makes the load an undo step for a text the person chose, and the handle's doc comments on both say so.

91. `src/lib.css` imports `./nesting-room.css`, legion's own, after `./outliner.css` (67).
    Its rules stop a list item's and a quote's indent where the box that holds the level leaves less than that indent and twenty zeros of the widest font a text block inside the level is drawn in (92), so a level past that point starts its content where the level that holds it starts its content, and a document nested deeper than its column is wide keeps its text inside the column.

92. `src/lib.ts` installs `nestingRoomPlugin` from `./nesting-room`, legion's own, after `cellLineWidthsPlugin` (79), with a comment naming `./nesting-room.ts`.
    It reads the fonts off the drawing, and gives a list item, a quote or a typed block the width of twenty zeros in the widest font of the text blocks it holds, its nested levels' included, as the custom property `--proof-nesting-room` of a node decoration, which the rules of 91 read in place of `20ch`.
    A level whose widest text is in its own font keeps `20ch`.
    A level is given its room only where the level around it, whose room it inherits, keeps another.

93. `src/lib.ts` takes `firstTextTiming` and `onFirstText` and installs `firstTextTimingPlugin(opts.firstTextTiming, opts.onFirstText)` from `./first-text-timing` right after `scrollerNamesPlugin`: a node decoration puts the host's Element Timing identifier on the document's first text block that holds words, so the host times the paint of the document's first words, and `onFirstText` tells the host whether the document holds any, so a document with none can have its host mark its own empty state.

94. `src/lib.ts` imports `saveInputBeforeTeardown` from `./flush-input`, legion's own, and the construction's new member of that name, declared on `ProofEditorConstruction` with its doc comment, calls it with the construction's view, so a host has the editor take the input its page holds that the editor has not read before it tears the editor down.
    The construction's `closeLinkBox` calls the function of that name from `./link-box`, legion's own, for a view that outlives its page.

95. The headless engine without Milkdown's editor.
    `src/block-schema.ts`'s `blockSchemaPlugins` gives way to `typedBlockSpecs`, which validates the schema and answers each type's name and `typedBlockSpec`; legion's own `./milkdown-plugins` wraps each of those specs in a `$nodeSchema` for the live editor.
    `src/dispatch-marks.ts`'s `dispatchAskAttr`, `dispatchAskSchema` and `dispatchMarkPlugins` give way to the plain spec `dispatchAskSpec`, whose `toDOM` spreads no attribute context, which nothing set; `./milkdown-plugins` wraps it in a `$markSchema`.
    `src/editor/schema/block-ids.ts` drops `blockIdSchemas`, its imports of the presets and of the fork's code-block and frontmatter schemas, and the `Ctx` and `$NodeSchema` types they needed; `./block-ids-plugin.ts` builds the live editor's block-id plugins (4).
    `src/lib.ts` takes `frontmatterSchema`, `codeBlockSchemaExt`, `proofMarkPlugins`, `dispatchMarkPlugins`, `blockSchemaPlugins`, `writtenListItemSchema`, `configureDispatchLinks` and `milkdownRemarkPlugins` from `./milkdown-plugins` in place of the fork's schema modules, `./dispatch-links`, `./dispatch-marks`, `./block-schema`, `./empty-list-paragraph` and `./remark-plugins`, and installs them without casts.
    `src/lib-headless.ts` builds its schema with `createProofSchema` without awaiting it, and keeps no document for a view context (`currentDoc`, `viewDoc`), which only the commonmark preset's paragraph writer read.
    `tests/headless-schemas.test.ts` and `tests/markdown-round-trip-corpus.test.ts`, legion's own, hold the headless and live paths to one another.

96. `src/lib.ts` installs `dispatchLinkOpenPlugin` when the host supplies an opener, in place of the fork's hover action card.
    The editor interprets the gesture and the host chooses the destination.
    `src/lib.css` omits the fork's hover action card styles.

97. `src/dispatch-action-bar.ts` builds the selection bar's buttons with `createButton` from `@legion/design/dom` in the `selection-bar` look, and `src/lib.css` drops the rules that drew them (`.dispatch-action-bar button`, its `:hover` and its `[data-touch="true"]` form).
    `src/lib.css` keeps the position and layer of the editor menu and the position of its gutter buttons, and drops the rules that drew the menu, its items, the buttons, and the link address box with its label, input and buttons.
    For a coarse pointer it keeps the menu rows at least 44 px tall at every width, and from 48rem it puts 16 px between the link address box's field and its buttons, so their touch areas stay apart.

98. The editor without the fork's mark popover.
    `src/lib.ts` installs neither `markPopoverPlugin` nor `arrowCommentPlugin`, which the fork installs for an editor with no `onMarkClick` and no `onMarkHover`, and registers no `window.proof` hook.
    The fork's `src/dispatch-popover-hook.ts` is not copied, `src/lib.css` omits the rules of the popover and of its strip on a phone, and `MarkAction` in `src/dispatch-marks.ts` omits the popover's acts.
    The selection bar is the only thing that the editor offers on selected words.

99. Linked images.
    `src/lib.ts` installs `linkedImageSchemas(opts.nativeLinkPath)` from `./milkdown-plugins` right after `commonmarkPreset`, and `linkedImagePastePlugin` from the same module right after `clipboard`; both wrap the plain specs and the paste transform of `./editor/schema/linked-image`, legion's own (`linkedImageNodeSpec`, `linkedImageLinkSpec`, `withoutImageLinkMarks`), and `src/lib-headless.ts` gets the same two specs in place of the image and link copies (95) through `createProofSchema` (`./proof-schema.ts`).
    That module's `remarkLinkedImages` runs right after `remarkInlineLinks` as a plugin of the parse list (59), and the headless serializer registers its writer as one of the list's extensions of how Markdown is written.
    So a link around one whole image is read as an image that keeps the link in its `link` and `linkTitle` attributes, and is drawn, pasted and written back with it, by the headless engine and by the live editor's paste and `setMarkdown`, each line feed and carriage return of its link title written as `&#10;` or `&#13;`.
    A copy out of Chromium holds the browser's own drawing of a picture that did not load right after that picture; the drawing does not count as content of the link, so the picture keeps the link, and a parse rule of the image leaves out the drawing's words.
    Table-cell HTML paste in `src/clipboard-paste.ts` also applies `withoutImageLinkMarks` after parsing each cell, since that path reparses HTML after the clipboard plugin's slice transform.

100. The editor's styles on the scale and the roles of `@legion/design`.
    `src/lib.css` and `src/outliner.css` take their text sizes, spaces, corners, colours and layers from that package's scale and roles, so a host of the editor loads its theme (`@legion/design/theme.css`).
    The menus, the link address box, the selection bar, the outline handle and the line that shows where a dragged block goes stand on the layer of the package's popups (`--layer-popup`); the gutter buttons have no layer of their own.
    `src/lib.css` omits the fork's rules that no element of this editor has (`.attestation-*`, `.mark-selection-bar*`, the variables of the provenance colours and gutter, and `--content-max-width`).
    It omits what the host draws: the default colours and font (the host gives `--bg-color`, `--text-color`, `--font-family` and the colours of code and quotes), the sizes of `h1` to `h3`, the size of code in a line, the colour of links, and the looks of inserted, deleted and replaced words (`span[data-proof="suggestion"]`, `.mark-replace-insert`) and of the words a comment is being written on (`.mark-compose-anchor`).
    It holds the rules of `h1` to `h3`, equal without their sizes, as one, sizes the code in a block, writes the line that opens a diagram's source in ordinary letters, and draws no line over that source.
    It keeps the fork's text of 16 px on a line of 1.6 with bold headings: a document's text is content, and content keeps its sizes when the controls around it move to the scale.
    It also keeps the indent of a list (`1.5em`), since the numbers in it grow with the text.
    In a slot (`.not-prose`), where the host draws parts of its own in smaller text, it keeps the fork's space under paragraphs, lists, their items, headings and code blocks, its space around a rule and its size of code, all measured from that text; the head and the foot of a decision's card are slots too, but there Dispatch's `styles.css` takes the editor's rules back.

101. A copy of a record's marked words, beside 9.
     `src/lib.ts` installs `recordMarkCopiesPlugin` from `./record-mark-copies` and `compositionPastePlugin` from `./composition-paste` right after `recordMarkHistoryPlugin`, with a comment naming both modules.
     It imports `editorViewOptionsCtx` from `@milkdown/core` and, in its last `config`, sets the view's own `clipboardTextSerializer` to that module's `copiedText`, over the schema, the editor's serializer and the names of `opts.blockSchema`'s typed blocks, with a comment saying why: the copy's plain text writes each typed block's id and no comment, suggestion or ask span.
     A paste or a drop keeps a record's mark only where no other text of the document carries it, and only where it moves or replaces text under that mark or brings it from this editor's own last copy or cut.
     A paste of plain text whose Markdown writes the mark itself keeps it too, where no other text carries it.
     The first paste of this editor's own last cut keeps it also directly beside text that carries it, since the two are then one place, but only while the text under the mark is exactly what the cut left and no block that is not drawn yet holds the mark: where the cut words are back, the paste is a second copy.
     A pasted cell keeps it also where the record marked the same words in the cell that it replaces; otherwise one repetition of the pasted cells keeps it.

102. `src/editor/schema/block-ids.ts`'s doc comment on `BLOCK_ID_ATTR` states the one rule for a duplicated id, a cut's move with it, which the block-id plugin and the document service's `EnsureBlockIDs` both follow.
     The doc comment on `createBlockIdsPlugin` (`./block-ids-plugin.ts`) says how the editor reads an edit for that rule, and `src/block-id-transfers.ts`, legion's own, holds the rules of a paste, a drop and a cut.

103. `src/lib.ts` installs `transfersPlugin` from `./transfers`, legion's own, which decides once how each paste, drop and cut came, right before `blockIdPlugins`, with a comment saying why: its paste and drop handlers run before every later plugin's.
    It leaves Milkdown's `syncListOrderPlugin` out of `commonmarkPreset`, and installs `copiedItemsPlugin` from `./copied-items`, legion's own, right after `clipboardPastePlugin`.
    That stands before `blockIdPlugins`, because it turns only a list with no block id yet into a numbered one.

104. `src/lib.ts` imports and installs `lineHostsPlugin`, routes the handle's `setLineHosts` through `./line-hosts`, and re-exports its `EditorLineHosts` and `LineHost` types.
    View decorations give the host a place to draw below a matching top-level paragraph and can hide the source paragraph in a saved version.
    A heading fold hides its paragraph's host until the heading opens again.

105. `src/lib.ts` takes `tableFrames` and installs the table and header node views from legion's own `./table-frames`, with the table scroller's label.
     It exports `EditorTableFrame` and `TableFrameOptions`, and uses the original table scroller naming plugin only where there is no frame.
     It places margin marks from a hidden source row at the table's frame, through `shownTableAnchor` from legion's own `./table-rows`.
     With `reveal`, `focusMark` and `focusBlock` call `revealTableRowsAt` from `./table-rows` on their element, which shows every row of a table whose first page hides that row, and then scroll to `shownTableAnchor` of the element, which is the table's frame while a sort, a search, a filter or a page the reader chose still hides the row.
     `@legion/proof-editor/table-rows` exports those DOM-only helpers, the page size and the first page's attribute directly from `src/table-rows.ts`, without loading the editor modules.
     `src/dispatch-action-bar.ts` reads `frozenTableSelection` from `./table-frame-protection` before drawing or acting on a table selection, and refreshes its controls when a table freezes or thaws.

## The two micromark copies

`src/directive-factories.ts` and `src/html-flow.ts` have no counterpart in the fork.
Each function of `src/directive-factories.ts` differs from its source in micromark-extension-directive 4.0.0 by the join, the type annotations and casts, the order of its imports (33) and the marks around `valueUnquoted` (64) alone.
`src/html-flow.ts` differs from micromark-core-commonmark 2.0.3's `dev/lib/html-flow.js` by the construct's name, the one line its notice quotes and the comment above that line, the import of `blankLine` from the package rather than a copy of it, the type annotations, and the order of its imports (33) alone.
Both sources are the files the packages published, before the repository's patches: `patches/micromark-core-commonmark@2.0.3.patch` changes neither.

## The Milkdown preset copies

`src/editor/schema/headless-schemas.ts` copies the node and mark schemas of `@milkdown/preset-commonmark` and `@milkdown/preset-gfm` 7.22.1, the table cell alignment of `patches/@milkdown%2Fpreset-gfm@7.22.1.patch`, and the table specs that prosemirror-tables 1.8.5's `tableNodes` builds for them, under their MIT notices, so the headless engine loads none of Milkdown's editor packages.
Each spec differs from its source by these edits alone: it is a plain spec in place of a `$nodeSchema` or `$markSchema` plugin; each attribute context the presets read is replaced by what it holds in Dispatch's editor, which is nothing, except the hard break's attributes, the heading id's default generator, and the link's, which `dispatchHrefAttribute` gives as `configureDispatchLinks` sets it; the emphasis and strong markers default to `*`, as the headless engine's remark options, which set neither, gave them; the paragraph writer leaves out the branch for `remark-preserve-empty-line`, which neither the editor nor the headless engine installs; each `parseDOM` rule's guard that refuses an element that is not an `HTMLElement` is one helper, `html`; `sanitizeLinkHref` is exported, for the anchor of a linked image (96); and the type annotations, the formatting and the names (`…Spec`).
`tests/headless-schemas.test.ts` builds the presets at the pinned version and fails when a copy differs from its preset in its attributes, content, groups, `parseDOM` rules (read on HTML elements and on SVG elements of the same names), `toDOM`, or Markdown runners, so a Milkdown upgrade that drifts fails it.

## The three schema copies of the pinned tarball

`src/editor/schema/proof-marks.ts`, `src/editor/schema/frontmatter.ts` and `src/editor/schema/code-block-ext.ts` copy the files at those paths of the pinned tarball (`docs/upstream.md`), not of the audit commit, which predates the nestable comment and suggestion spans and still wraps the two nodes in `withBlockIdSpec`.
Each differs from its source by these edits alone: each schema is a plain spec (`proofSuggestionSpec`, `proofCommentSpec`, `proofFlaggedSpec`, `proofApprovedSpec`, `proofAuthoredSpec`, listed in `proofMarkSpecs`; `frontmatterSpec`; `codeBlockSpecExt`) in place of a `$markSchema` or `$nodeSchema` plugin; the `$markAttr` and `$nodeAttr` contexts, which nothing set, are gone, with their spread in each `toDOM`; `frontmatter.ts` exports its spec alone; `code-block-ext.ts` drops `stripProofFromMeta`, which nothing called, the unused `childOffset` parameter of `extractProofMarks`' loop, the unused `Mark` import, and the `meta` its writer computed and never used, reads `btoa`, `atob` and `Buffer` through typed casts, and writes a fence's `meta` only when the block holds marks; the source's comments are gone, as `tools/uncomment` strips them; and the type annotations (30) and Biome's formatting.
The live editor wraps the same objects in `./milkdown-plugins` (95).
