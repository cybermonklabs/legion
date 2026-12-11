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
    `src/lib.ts` installs no `typedBlockRemarkPlugin`: its typed-block step is `remarkLiveTypedBlocks` from `./read-only-directives`, the `'live'` mode of the parse list's typed-block step (59), after the mark plugins.
    `src/lib.ts` calls `relaxAskContentCheck(schema)` from `./ask-content` before it binds the shared document, and installs `./ask-content-plugin`'s `keepUnselectedAskBlocks` (`.use(keepUnselectedAskBlocks)`) and its `brokenAskInputGuards` through the view's direct props, composed as kinds 65 and 66 describe.
    `src/lib-headless.ts` builds its schema through `createProofSchema` (`./proof-schema.ts`), which calls `relaxAskContentCheck` after building the schema, and `src/lib-headless.ts`'s `parseMarkdown` and `readOnly` comments name the live editor's step.
    `src/lib-remark-directive-plugin.ts` drops `typedBlockRemarkPlugin`.
    `src/typed-block-commands.ts`'s `retype` and `canRetype` take the body through `retypedBody`, which requires the typed node's content to match it, so a block is never retyped into an ask it cannot be.

22. `src/lib-remark-directive-plugin.ts` registers `directiveContainerSyntax` from `./directive-container` in place of micromark-extension-directive's flow container; `containerDirectiveSyntax`, that package's import and the `micromark-util-types` import it needed are gone, and the plugin's doc comment says which construct it registers.

23. `src/block-schema.ts`'s default mode refuses a `:::name{...}` paragraph line standing inside `maxDirectiveNesting` directives (imported from `./directive-container`), an opener the tokenizer left as text: `rejectUnsupportedDirectiveSyntax` counts the `containerDirective` nodes around each paragraph, and `unsupportedDirectiveReason` takes that count.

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
    Such an attribute holds `null`, which y-prosemirror leaves out of the element it writes, where `undefined` would be written as a key with no value, and so does a staged attribute (one whose `creatable_since` is above its `since`) with no default once the editor may create it, so that a build which does not read it is given no key for it (`writtenDefault`, read by `schemaAttrs` and `directiveAttrs`).
    The markdown a block writes leaves out an attribute that holds `null` (`markdownAttrs`).
    The commands offer, insert, retype into and write only the typed blocks, attributes and enum values the editor may create (`creatable`, `creatableValue`).
    `src/lib.ts`'s `installCreationGate` makes a markdown parse through `parserCtx` (a text/plain paste, a suggestion's accept) and an editable editor's `setMarkdown` throw for content holding a node, mark, typed block, attribute or enum value the editor may not create yet (`assertCreatable`), and puts `creatableDomParser` in `schema.cached`, so an HTML paste or drop reads no such node or mark, and `parsedDomAttrs` reads no typed block's section holding such an attribute or value.
    A read-only editor's `setMarkdown`, the collab sync and the headless engine still read all of them.

28. Editors that write no marks of Proof's own.
    `src/lib.ts`'s `proofMarks` option (true by default): set to `false`, the editor installs neither `authoredTrackerPlugin`, nor `markPopoverPlugin` and `arrowCommentPlugin`, nor `dispatchActionBarPlugin`, and registers no popover hook.
    So it offers no Comment, Suggest or Ask on a selection and writes no mark from one, records no authorship on what a person types, and its `commentOnSelection` answers false; `CreateProofEditorOptions` and `commentOnSelection`'s comment say so.
    Dispatch sets it for a priority's description, which it saves as markdown; `tests/proof-marks.test.ts` holds both settings.

29. A bare `dispatch://` address is read whole by the headless engine and by the live editor's paste and `setMarkdown`: `remarkKeepAddressesWhole` from `./whole-addresses` runs right after remark-gfm, as a plugin of the parse list that both copies register (59).

30. Annotations, casts and assertions that make a file type-check, each of which erases before runtime.

31. `src/lib.ts` imports `linkSchema` from `@milkdown/preset-commonmark` and uses it right before `commonmark`, with a comment saying why, and `src/lib-headless.ts` gets the same `linkSchema`-first order and `new Set(plugins)` deduplication loop through `createProofSchema` (`./proof-schema.ts`), so `link` is the schemas' first mark and a link whose words hold a mark is drawn as one anchor that holds them.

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
    In `src/block-schema.ts`: the `ask` attribute kind, read through `askReferenceProblem` from `./block-pointers`; a type's `parents`, which `validateBlockSchema` checks, and which put the type in no node group but after the content of each parent it names (`admittedAfterContent`, `typedBlockContent`, `TypedBlockSpecContext`); an attribute whose `markdown` is false, which markdown neither carries nor sets; a server attribute, which holds no default (`writtenDefault`); and a paste of a typed block naming something of another issue than the document's, which is not read as that block (`otherIssueRefusal`, and `blockSchemaPlugins`' `documentRef`).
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
    `sublistOnMarkerLineSchema` keeps block ids and writes a list item that opens with an empty paragraph and holds a heading or a sublist next without that paragraph, so the heading or the sublist's first line goes on the item's marker line, as the Go renderer writes it.
    It does so for a heading of any level, and for a sublist only where that line can interrupt a paragraph: the sublist is a bullet list or an ordered list starting at 1, and the first line of its first item holds more than list markers.
    It writes a task that holds another block after a first paragraph written as nothing as a plain item, whatever that block is, which the rules here then take as any other item: a task's box cannot stand before a line break, no Markdown reads an empty task back as a task, and the Go renderer writes a task whose first paragraph is empty as a plain item, whatever follows that paragraph.
    It writes every other task as the preset writes it.
    It also writes a spread first sub-item that stands right after a paragraph of words and holds an empty paragraph and then a block other than a paragraph or a list, without that paragraph, so the block's first line goes on the sub-item's marker line, as the Go renderer writes it, and stays right after the words.
    It writes the first item of a list that stands right after a table in a tight list item, where that item opens with an empty paragraph and then another block, without that paragraph too (`opensListRightAfterTable`), so that no marker stands alone on the line right after the table's last row, which Go's reader would take as a row of the table.
    Both files take their Markdown writer's handlers and `join` rules from `./markdown-writer-options` (74), which includes `nonInterruptingSublistJoin`.
    It changes the lines between a list item's blocks in five places.
    It writes no blank line after an item's empty first paragraph, before any block: that paragraph is written as nothing, the marker stands alone on its line, and CommonMark lets an item begin with at most one blank line, so a blank line there would end the item at its marker and every later block would read back outside it.
    It writes one blank line between a quote or a list that ends in a paragraph holding text and a block that cannot open on the line after it, and between two quotes, so that block does not read back as a lazy line of that paragraph or as more of the quote.
    It writes no blank line between a list that ends in an empty item, written as its marker alone, and the next block of the item that holds the list, as the Go renderer's `blanksAfterList` gives: goldmark, whose block parser Go's reader keeps, ends the item at a blank line after an empty item inside it, so Go's reader refuses that Markdown, while on the next line every block opens as the item's next block, since the list ends in no paragraph.
    It writes one blank line between a table and a block whose first line would read as one more row of it: a paragraph, another table, a heading written setext, an ordered list starting at a number other than 1, and a list whose first item holds only an empty paragraph, as the Go renderer's `continuesTable` gives.
    It writes one blank line after a list item's paragraph that holds text, when the block right after that paragraph is a list that cannot interrupt it: an ordered list starting at a number other than 1, or a list whose first item still opens with an empty paragraph followed by nothing or by any block (an item that `sublistOnMarkerLineSchema` writes on its marker's line reaches remark without that paragraph).
    The blank line makes the sublist read back as a list and not as more of the paragraph.

69. `src/lib.ts` installs `codeHighlightingPlugin` from `./code-highlighting-plugin`, passes the host's optional `highlightCode`, and re-exports only the `CodeHighlighter` and `CodeToken` types from `./code-highlighting`.
    It colours code with view decorations, without changing document nodes.
    `src/lib.css` replaces the unused Prism token rules with the foreground-only `.proof-code-token` rule.
    Dispatch owns the language table, Shiki worker, request queue and read-only styles.

70. `src/lib.ts` installs `authoredTrackerPlugin` from `./authored-tracker`, legion's own, in place of upstream's.
    It marks only the text a keystroke left in the document, mapped through that keystroke's transactions, so a block's marker that an input rule takes on an empty line (`## `, three backticks and a space, `> `) puts no authorship mark on the next block.

71. `src/lib.ts` installs `caretThroughTheirChangesPlugin` from `./caret-through-their-changes`.

72. `src/lib.ts` installs `caretBeforeEnterPlugin` from `./caret-before-enter`, and right after it `caretOnFocusPlugin` from `./caret-on-focus`.

73. `src/dispatch-action-bar.ts` offers Define beside Comment, Suggest and Ask where the host passes `onDefine`, on every access and only for a selection that holds text: it writes no mark, calls `onDefine` through `ActionBarController.act` and keeps the bar hidden over that selection until it changes, while on a view only read its `mousedown` listener on the editable takes a press inside that selection as a press on words (`pressOnDefinedWords` from `./define-press`); `positionBar` keeps the bar inside the editor's own column where it fits there; and its exported `defineSelection`, which `src/lib.ts` exposes on the handle beside its `onDefine` option, reads the page's selection first (`selectionToDefine` from `./define-press`) and takes the same path, with `tests/define-selection.test.ts` holding both.

74. `src/lib.ts` and `src/lib-headless.ts` import `markdownWriterOptions` from `./markdown-writer-options`, with a comment naming the module, in place of their own handler and join lists and the imports those lists used.
    `src/lib.ts` gives it to `ctx.update(remarkStringifyOptionsCtx, …)`; `src/lib-headless.ts` gives its answer to remark-stringify in `serializeProcessor`.
    It preserves the writer's other options and handlers, adds `proofMark`, whose handler is `proofMarkHandler` from `./proof-mark-writer` (80), and `dispatchMark`, `hardBreakHandlers` (`root`, `break`, `html`) and `nonInterruptingSublistJoin` (68), uses the standard strong and emphasis handlers for marks of spaces or tabs alone and for word marks whose selected delimiter needs flanking encoding in a run containing such a mark, and wraps GFM's delete handler for space-only marks alone.
    They write the final run of hard breaks of a paragraph or a heading, every break after its last other inline node, as nothing: in a paragraph the `break` handler, and in a heading the `root` handler's pass, which takes that run off each heading before any block is written, so that it reads back as a heading at its level with no backslash.
    Both writers build the tree for each writing, so the pass may change a heading's `children` without changing the document.
    No writer option supplies a `heading` handler, so the directive-like-line escape's remark extension keeps that handler; among the other option keys only `delete` overlaps an extension's handler, and its wrapper delegates to GFM's own handler.
    In a paragraph outside a table cell, and in a heading of level 1 or 2, which remark writes setext, its lines as a paragraph's, they write a hard break that stands right before inline HTML as the Go renderer writes it: a backslash, a line ending, then the HTML, four spaces past the paragraph's content where either reader opens a block of HTML at the start of the line (micromark, or goldmark's block parser, which Go's reader keeps).
    In a heading of level 3 to 6 and in a table cell, where the default writes a hard break as a space, both handlers write a break before inline HTML, and the HTML, as the defaults do.
    After text that ends in a backslash, where the default writes a hard break with a line ending, they write two spaces in place of its backslash, as the Go renderer writes it.
    Its shared `text` handler writes a text of U+0020 spaces or U+0009 tabs alone through remark's default at a line's edge.
    Inside a strong, emphasis or delete mark that holds only spaces or tabs, including nested marks, it writes each space or tab as a character reference.
    A space inside a mark that also holds words keeps its previous text handler and bytes.
    For space-only delimiter marks and word marks that need flanking encoding in their region, it encodes neighbouring letters, an astral code point as one reference, where a delimiter beside punctuation would otherwise read as text; it writes an astral first or last character of such a word mark as one reference too, since the standard handler encodes the characters beside its delimiter runs inside the mark as well as outside.
    Before any strong or emphasis mark is written, it regroups each run of strong and emphasis siblings that holds one of spaces or tabs alone, dropping the empty texts between them, so that no two delimiter runs merge: touching space-only marks of one type become one mark.
    Word marks joined by space-only marks form a chain, and a lone word mark is a chain too: each chain writes `*` when any of its own handlers writes `*`, or when `_` cannot open or close one of its word marks beside the region's outer text, and keeps `_` otherwise; the space-only marks among them take the other delimiter, and those beside no word mark take the writer's option.
    Where two chains meet with touching word marks of two types, the later chain takes the opposite delimiter to the earlier one, its space-only marks with it, so a closing and opening delimiter run cannot merge at punctuation.
    Touching word marks of one type that then write one delimiter become one mark; word marks outside such a run keep their nodes and delimiters.
    One rule in `markdown-writer-options.ts` checks each word mark's opening and closing delimiter against its inner character and its outer neighbour; an underscore between letters cannot open or close, and neither delimiter can face inner whitespace or inner punctuation beside an outer letter.
    It reads each edge as a whole code point and requires the delimiter to work in both readers.
    Go reads an emoji, flag or ZWJ sequence as punctuation and the browser reads its first UTF-16 unit as a letter, so a delimiter between one and a letter requires encoding.
    A word mark whose delimiter still needs flanking encoding, including when alternation requires `_`, uses the standard handler for that call, with its selected delimiter, rather than a separate encoder; every other word mark keeps its previous handler.
    The root handler regroups the whole tree first; a tree written from another node is regrouped one parent at a time, at the first strong or emphasis call under that parent.
    Each writer state keeps its own selections, so reusing a tree and the writer options with changed delimiter options recomputes them.
    Before writing, it removes an empty text immediately before a space-only mark, which Milkdown can leave when it moves an outer mark's edge space, so no reference to a nonexistent character is written.
    The transformer keeps spaces and tabs inside every space-only mark, links and record marks included; marks that also hold words keep Milkdown's edge-space placement.
    Every other text and delimiter mark keeps its previous handler.

75. A paragraph's lines, a task item's first paragraph, and source lines.
    `src/block-schema.ts`'s `rejectUnsupportedDirectiveSyntax` keeps an `ancestors` stack of the nodes around each paragraph.
    It builds the document's LF view once per call with `lineFeedText` from `./line-feeds`, Legion's own module.
    Beside it, once per call too, it makes the view's paragraph line reader with `paragraphLineReader` from `./paragraph-lines`, Legion's own module, from the view and `unsupportedDirectiveReason` itself.
    For each paragraph it calls that reader once, with the paragraph's start and end offsets in the tree, the ancestors, whether the paragraph opens with a checkbox and the count of directives around it.
    That call judges the paragraph's lines as the document service reads them and gives the first it refuses, in document order: that line's offset in the view and its reason, or nothing.
    Where it gives a line, the copy throws an error whose message is `line <n>: ` then the reason, where n is the line that `lineNumber` from `./line-feeds` gives for that offset.
    It calls `lineNumber` only when throwing, so the reported line does not depend on the task extension's line number and costs one document-prefix scan at most.
    `MarkdownNode` carries a list item's `checked`, by which `reject` finds a task item's first paragraph, the one paragraph it marks as opening with a checkbox.

76. `src/block-schema.ts` exports `unsupportedDirectiveReason`, the refusal of a paragraph line that `rejectUnsupportedDirectiveSyntax` throws, so that the Markdown writer's escape (`./directive-like-lines`, Legion's own) decides which lines a reader refuses through the reader's own grammar, at no directive around a line.

77. The generic `minutes` attribute kind, with its parser, numeric validator and canonical writer in legion's own `src/minutes-attribute.ts`.
    In `src/block-schema.ts`: `parseAttribute` delegates the kind to that module, the typed-value union admits numbers, `validateBlockSchema` checks numeric defaults, and `attributeText` takes the type and attribute names and delegates minutes for both Markdown and DOM output.
    In `src/typed-block-commands.ts`: `TypedBlockAttributeValue` admits numbers and `validateValue` delegates the kind to the same numeric validator.
    `src/tests/block-schema.test.ts` drives a fixture schema through parsing, editing, JSON, Yjs, Markdown and the DOM copy rules, including zero defaults and refused values.
    Its written-value corpus is `packages/contracts/fixtures/minutes-attribute-values.json`, shared with Go's behavior tests.

78. `src/lib.ts` installs `cellLineWidthsPlugin` from `./cell-line-widths-plugin`, with a comment naming `./cell-line-widths.ts`: a hidden box at the end of each table cell holds the cell's one-line width for the host's table rules, written into the box's own DOM, so no transaction redraws the view.

79. A table cell whose column aligns nowhere holds `"none"`.
    `src/lib.ts` installs `liveTableCellSchemas` from `./table-cell-alignment` right after `sublistOnMarkerLineSchema`, with a comment saying why: they replace the block-id plugins' `table_cell` and `table_header` with schemas whose Markdown parser stores `"none"` for a `---` column, where the preset's stores `null`.
    Its `setDocumentJSON` passes the document it rebuilds through that module's `withNullAlignmentsAsNone`, so a cell another reader built with a `null` alignment holds the `"none"` a Markdown load stores, and the comment beside it says so.
    Right after `liveTableCellSchemas` it installs that module's `noneInHeaderCells`, with a comment saying why: a header cell over a body cell a change makes or replaces stores `"none"` too, so an editor of an earlier release, which reads a cell with no alignment as `"left"`, reads the column as this one does.

80. Text under a mark span takes the Markdown writer's own escapes, through legion's own `./proof-mark-writer`.
    Both writers take `proofMarkHandler` from `./proof-mark-writer`, in place of the fork's `proof-sdk-upstream/src/formats/remark-proof-marks`, through `markdownWriterOptions` (74): `./markdown-writer-options` imports it, with a comment naming `./proof-mark-writer.ts` above its `proofMark` entry, and `src/lib.ts` and `src/lib-headless.ts` import neither the fork's handler nor this one themselves.
    `src/dispatch-marks.ts` imports `writeSpanMark` and `spanMarkPeek` from `./proof-mark-writer` and the `State` and `Info` types from `mdast-util-to-markdown`; its `dispatchMarkHandler`'s doc comment names `./proof-mark-writer` as the module of the `proofMarkHandler` registered beside it, and the handler names its `state` and `info` parameters with those types, writes an ask through `writeSpanMark` when the writer passes them, with a comment naming `./proof-mark-writer.ts`, and takes `spanMarkPeek` as its `peek`.
    Called without the writer's state, it answers `renderDispatchMarkNode` as before, so the inline renderer's call of the fork's `proofMarkHandler`, which passes no state, still works.
    `src/dispatch-marks.ts` drops the fork's comment above that call, the inline renderer's `proofMark` case, which said a Proof mark inside an ask is written through the fork's `proofMarkHandler`, and that an ask inside a Proof mark loses its span for want of an edit of the fork's own renderer.
    With the writer's state, both are written through `./proof-mark-writer`, whose `proofMarkHandler` drops that span by choice (below), and the case runs only for a call without the writer's state.
    `writeSpanMark` keeps the tags each mark's renderer writes, and writes the mark's children through the writer's own phrasing, so the content under any of Proof's five marks or an ask, its text and each link, code span, emphasis or strong in it, is written as the same content without the span's mark.
    It escapes a trailing backslash that would consume the closing tag's `<`.
    An inner emphasis or strong does not change the character after the span: the writer's own phrasing drops its request to encode the character after it, which follows the closing tag.
    `spanMarkPeek` answers a span's first character, `<`, so the writer does not write a nested span again to peek at it.
    `proofMarkHandler` writes an ask inside a Proof mark as the ask's words alone, without its span, as the fork's inline renderer writes it.

## The two micromark copies

`src/directive-factories.ts` and `src/html-flow.ts` have no counterpart in the fork.
Each function of `src/directive-factories.ts` differs from its source in micromark-extension-directive 4.0.0 (its snapshots under `copies/sources/micromark-extension-directive-4.0.0/`) by the join, the type annotations and casts, the order of its imports (33) and the marks around `valueUnquoted` (64) alone.
`src/html-flow.ts` differs from micromark-core-commonmark 2.0.3's `dev/lib/html-flow.js` (`copies/sources/micromark-core-commonmark-2.0.3/`) by the construct's name, the one line its notice quotes and the comment above that line, the import of `blankLine` from the package rather than a copy of it, the type annotations, and the order of its imports (33) alone.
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
