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
    `creatable` is defined in `src/creatable.ts` beside `mathCreatable`, a module with no run-time import that a page can load without the editor, and `src/block-schema.ts` imports and re-exports it.
    `src/lib.ts`'s `installCreationGate` makes a markdown parse through `parserCtx` (a text/plain paste, a suggestion's accept) and an editable editor's `setMarkdown` throw for content holding a node, mark, typed block, attribute or enum value the editor may not create yet (`assertCreatable`), and puts `creatableDomParser` in `schema.cached`, so an HTML paste or drop reads no such node or mark, and `parsedDomAttrs` reads no typed block's section holding such an attribute or value.
    A read-only editor's `setMarkdown`, the collab sync and the headless engine still read all of them.

28. Editors that write no marks of Proof's own.
    `src/lib.ts`'s `proofMarks` option (true by default): set to `false`, the editor installs neither `authoredTrackerPlugin`, nor `markPopoverPlugin` and `arrowCommentPlugin`, nor `dispatchActionBarPlugin`, and registers no popover hook.
    So it offers no Comment, Suggest or Ask on a selection and writes no mark from one, records no authorship on what a person types, and its `commentOnSelection` answers false; `CreateProofEditorOptions` and `commentOnSelection`'s comment say so.
    Dispatch sets it for a priority's description, which it saves as markdown; `tests/proof-marks.test.ts` holds both settings.

29. A bare `dispatch://` address is read whole by the headless engine and by the live editor's paste and `setMarkdown`: `remarkKeepAddressesWhole` from `./whole-addresses` runs right after remark-gfm, as a plugin of the parse list that both copies register (59).

30. Annotations, casts and assertions that make a file type-check, each of which erases before runtime.

31. `src/lib.ts` imports `linkSchema` from `@milkdown/preset-commonmark` and uses it before `commonmark`, with only `mathInputPlugin` (83) between them, and a comment saying why, and `src/lib-headless.ts` gets the same `linkSchema`-first order and `new Set(plugins)` deduplication loop through `createProofSchema` (`./proof-schema.ts`), so `link` is the schemas' first mark and a link whose words hold a mark is drawn as one anchor that holds them.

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
    `src/lib.ts` and `src/lib-headless.ts` register every remark plugin of their parse from the one list of `./remark-plugins`, legion's own, in its order, so the live editor and the headless engine read a body alike, and import none of the plugins the list registers.
    `src/lib.ts` uses `commonmark` and `gfm` without the remark plugins Milkdown registers in them, each `$remark` whole, its options' context with it, so the paragraph's writer writes an empty paragraph and an empty cell as the headless engine writes them (`PRESET_REMARK_PLUGINS`, `commonmarkPreset` and `gfmPreset`), registers `milkdownRemarkPlugins` once, right after `gfm`, in place of its `$remark` plugins (`remarkProofMarksPlugin`, whose import from `proof-sdk-upstream` is gone, `remarkDispatchMarksPlugin`, `libraryRemarkFrontmatterPlugin`, `libraryRemarkDirectivePlugin` and the typed-block step), with the soft-break step's `'inline'` mode, which reads a soft break as the commonmark preset's `remarkLineBreak` did, and parses in `setMarkdown` through a processor of its own from `applyParseRemarkPlugins` over `unified().use(remarkParse)` in place of a copy of `remarkCtx` with `remarkSoftBreakAsSpace`, each with a comment saying why.
    `src/lib-headless.ts`'s `buildParser` registers the list through `applyParseRemarkPlugins` in place of its chain of `.use(...)` calls and its policy branches, and its `serializeProcessor` registers the list's syntax extensions through `applySerializerRemarkPlugins`, in the list's order, in place of remark-gfm, remark-frontmatter and `remarkContainerDirectives`, each with a comment saying why.
    `src/dispatch-soft-breaks.ts`'s comment on `isSoftBreak` says that the one list's soft-break step is either that transform or `remarkLineBreak`'s reading (`'inline'`), never both, so where the transform runs a soft break is a line ending in a text node.
    `src/lib-remark-directive-plugin.ts` drops `libraryRemarkDirectivePlugin` and its `$remark` import, and `src/dispatch-marks.ts` drops `remarkDispatchMarksPlugin` and the `$remark` of its import from `@milkdown/kit/utils`: the list registers the plugins the two wrapped, `remarkContainerDirectives` and `remarkDispatchMarks`, and nothing reads either wrapper.
    `src/lib-remark-frontmatter-plugin.ts` keeps `libraryRemarkFrontmatterPlugin`, which nothing registers either, so that the file stays one of the 23 copies.

60. A load repairs no table.
    `src/lib.ts` puts `proofTableEditingPlugin` from `./table-editing`, legion's own, in `gfm`'s place of `tableEditingPlugin`, and its `setMarkdown` and `setDocumentJSON` load their document through `./document-load` (91), which sets that module's `DOCUMENT_LOAD_META` on the transaction that loads it: prosemirror-tables' `fixTables` waits for a table's first edit.

61. `src/lib.ts` calls `configureListTab` from `./list-tab` beside `configureDispatchLinks` to remove only Tab and Shift-Tab from the commonmark preset's `listItemKeymap`, and installs `listTabPlugin` after the reference picker.

62. The collab-free display entry (`@legion/proof-editor/display`).
    `src/editor/schema/block-ids.ts` keeps the schema half and `withBlockIds`, and drops the ProseMirror plugin half and its `y-prosemirror` import, which move to `./block-ids-plugin.ts`; `src/tests/block-ids.test.ts` and `src/tests/typed-block-commands.test.ts` import `createBlockIdsPlugin` from `../editor/schema/block-ids-plugin.js`.
    `src/lib-headless.ts` builds its schema through `createProofSchema` (with `MarkdownParsedSpec`) from `./proof-schema.js` instead of calling `Editor.make()`, and imports and re-exports `SoftBreaks` and `RawHtml` from `./markdown-policies.js`.
    `src/lib.ts` imports `blockIdPlugins` from `./editor/schema/block-ids-plugin` and `brokenAskInputGuards` and `keepUnselectedAskBlocks` from `./ask-content-plugin`, with the two comments beside their installation naming `./ask-content-plugin.ts`.

63. What Dispatch's editor widget module and its node views take from the editing entry (`.`), so that the web app imports no editor library itself.
    `src/lib.ts` re-exports `DOMSerializer` and `ProseMirrorNode` from `./display`, `TextSelection` from `@milkdown/kit/prose/state`, `EditorView`, `NodeView`, `NodeViewConstructor` and `ViewMutationRecord` from `@milkdown/kit/prose/view`, and Yjs's `Doc` as `YDoc`.
    It re-exports legion's own `createProofDoc` from `./proof-doc`, `holdEditsToBlock` from `./block-edit-hold`, and `AnchoredNodeView`, `askBlockEditingPlugin`, `editingAskBlockPos`, `portalSlot`, `readingsInOpenAsks`, `readingsInOpenAsksPlugin`, `SchemaBlockView`, `SlottedBlockView`, `AnchoredBlock`, `AnchoredBlockHost` and `AskStateOf` from `./typed-block-views`.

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
    It writes a task whose first child is an empty paragraph and whose second child is a bullet list, an ordered list or a heading as a plain item, which that rule then takes as any other item: a task's box cannot stand before a line break, no Markdown reads an empty task back as a task, and the Go renderer writes an empty task as a plain empty item and refuses one that holds more.
    It writes every other task as the preset writes it.
    It also writes a spread first sub-item that stands right after a paragraph of words and holds an empty paragraph and then a block other than a paragraph or a list, and that is not a task, without that paragraph, so the block's first line goes on the sub-item's marker line, as the Go renderer writes it.
    Otherwise remark would write the empty paragraph as nothing, which leaves the marker alone on its line, and put a blank line after it.
    CommonMark lets an item begin with at most one blank line, and the bare marker's line is that one, so the blank line after it ends the item at its marker and the block reads back outside it.
    Both files also give their markdown writer that module's `nonInterruptingSublistJoin` as a `join` rule beside its `handlers`: `src/lib.ts` in `remarkStringifyOptionsCtx`, `src/lib-headless.ts` in `serializeProcessor`'s remark-stringify options.
    It writes one blank line after a list item's paragraph that holds text, when the block right after that paragraph is a list that cannot interrupt it: an ordered list starting at a number other than 1, or a list whose first item still opens with an empty paragraph followed by nothing, by a list, or, in an item that is not a task, by any block but a paragraph (an item that `sublistOnMarkerLineSchema` writes on its marker's line reaches remark without that paragraph).
    The block before the list must be that paragraph itself, not a list or a quote that ends in one, which the Go renderer's `blockEndsInParagraph` also takes.
    The blank line makes the sublist read back as a list and not as more of the paragraph.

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
    `src/lib.ts` installs `liveTableCellSchemas` from `./table-cell-alignment` right after `sublistOnMarkerLineSchema`, with a comment saying why: they replace the block-id plugins' `table_cell` and `table_header` with schemas whose Markdown parser stores `"none"` for a `---` column, where the preset's stores `null`.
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
    The read takes the current view and range, skips a hidden or destroyed bar, a touch selection or an invalid range, and reuses no coordinates from earlier frames.
    `hideBar` and `destroy` cancel a pending read; the scroll and resize handlers keep their own reads.
    `src/tests/dispatch-action-bar-position.test.ts` holds and runs the frame callbacks to check coalescing, the current view and range, fresh coordinates, cancellation and invalid ranges.
    Its cancellation row hides the bar by turning the view read-only with `'read'` access, so the range stays valid and a late callback meets the check for a hidden bar.
    Its existing fine-pointer, two-editor selectionchange and mouse-overrides-coarse rows run the frame before reading the position.
    The fine-pointer row's name, "fine-pointer selections still appear immediately above their selection", becomes "fine-pointer selections show immediately and are positioned above their selection in the next frame", since the position now comes in the next frame.

83. Native math.
    `src/lib.ts` registers the math schemas from `./math` (`mathSchemas`) after the code-block schemas, and `src/lib-headless.ts` reads them through `createProofSchema` (`./proof-schema.ts`, 62), which registers them at the same place.
    The schema always reads math nodes; the parse list's math step (59), `remarkMath` from `./math`, parses new math only where the manifest allows creation: `src/lib.ts` gives `milkdownRemarkPlugins` and `setMarkdown`'s parse, and `src/lib-headless.ts` its parse and `applySerializerRemarkPlugins`, the `math` policy `mathCreatable` answers.
    The live editor installs `mathInputPlugin` before commonmark and `mathViewPlugin` from `./math-view`.
    Its code-block view receives the manifest too, so a stored `math` code fence draws as a formula, through `./math-view`'s `mathNodeView`, only where the manifest lets the editor create math.
    The tokenizers and source canonicalizer are in `./math`; attention planning and whole-unit readback are in `./fused-delimiter-runs` and `./attention-readback`, and formula views are in `./math-view`.
    Both entry points import `withoutEmptyInlineMath` and `withTextGroupSoftBreaksAsSpaces` from `./math` and apply them in that order before Markdown serialization.
    The first leaves out an erased inline formula, or one whose canonical source (`canonicalInlineSource`) is empty, so that such a formula writes no text or empty mark wrapper; the second writes each soft break of a textblock holding a formula whose canonical source holds `\text{` as a space, as pmdoc's writer does, so that the break ends no line of the boundary scan.
    The boundary writer may spell such a space as a soft line ending, or use code-span line-ending padding, to keep a later literal brace off the formula's line without changing its source.
    A code span the boundary scan reads, after a formula holding an open text group, is written by the boundary writer itself (`boundaryCodeSpan`), with its literal value and line endings unchanged as in pmdoc; every other code span is written by the writer as before.
    A boundary slot uses a free one- or two-backtick fence where available, which cannot open a fenced code block; padding is accepted only where every value line, including the last line's padding space and closing fence, continues the paragraph in both readers.
    Each reader-backed line verdict is cached for the write, across textblocks and slot restarts.
    Without a line slot, a verb containing an apparent text-group opener is split into verbs with the same literal content; a space in that content is never a boundary escape.
    Pieces of a split verb after a control word, `^` or `_` stay in one brace group, so the consumer still receives one argument.
    The math writing grammar also escapes closing braces in footnote references and definitions together; base-grammar labels keep their previous spelling.
    The live entry point wraps `serializerCtx` after editor construction, covering clipboard copies as well as `getMarkdown`; the headless entry point wraps `serializeMarkdown`.
    The live math view removes that node when the caret leaves a source whose canonical form is empty, makes each edge of an inline formula one caret stop for the arrow keys, Backspace and Delete, and moves an end of a selection that lies in a formula's source, while the selection reaches past the formula, to one of the formula's edges.

84. `src/lib.ts` takes `scrollerLabels` (`ScrollerLabels`, re-exported from `./scroller-names`), passes it to `mermaidCodeBlockPlugin` and `mathViewPlugin`, and installs `scrollerNamesPlugin(opts.scrollerLabels)` so overflowing Mermaid previews, display formulas, code blocks and tables carry the host's accessible names.

85. `src/lib.ts` and `src/lib-headless.ts` import `autolinkHandlers` from `./autolink-address`, legion's own, and spread it in their markdown writer's `handlers` right after `hardBreakHandlers` (74), as its `link` handler, with a comment naming the module: `src/lib.ts` in `remarkStringifyOptionsCtx`, `src/lib-headless.ts` in `serializeProcessor`'s remark-stringify options.
    A link that mdast-util-to-markdown's own handler writes as an autolink is written `<`, its address and `>`, with no backslash escape, since neither reader reads one inside `<…>`.
    In a table cell, one whose address holds `|` is written in upstream's bracketed form, where the pipe is escaped, as the Go renderer writes it.
    Upstream's handler writes every link and decides which are autolinks; each writer's own `text` handler writes the text of every other link.

86. `src/lib.ts` installs `wholeTextInputPlugin` from `./whole-text-input`.

87. `src/lib.ts` installs `linkPreviewsPlugin` from `./link-previews`, passes the host's optional `drawLinkPreview`, and re-exports only the `LinkPreviewDrawer` type from it.
    It draws the host's drawing under a paragraph that holds one link and nothing else as a widget decoration, without changing document nodes.
    Dispatch owns which links it draws (a GitHub line link's lines), the read of them and the drawing's styles.

88. `src/lib.ts` installs `taskFormCommentPlugin` from `./task-form-comment-plugin` right after `taskCheckboxesPlugin`, with a comment saying what it draws, and `src/lib.css` holds the rule that hides the comment it marks (`.dispatch-task-form-comment`) and the rule that draws the mark of a hidden comment the selection covers (`.dispatch-task-form-comment-selected`).
    The plugin marks the comment through a view decoration; the class keeps its element in the line as a box of zero width with its text clipped away, so the browser keeps a caret target on each side as it does beside a comment it draws.
    While a node selection of a hidden comment or a text selection over it covers it whole, the plugin gives its element the second class too, read from the selection alone; that rule's outline, inside an editable view alone (`.ProseMirror[contenteditable="true"]`), draws a mark as wide as a caret in `Highlight`, changes no layout and shows no glyph of the comment, so a person sees what the next key replaces.
    The plugin writes no transaction and handles no input; the document, its Yjs fragment and Markdown keep the comment, and the editor's ordinary input paths handle typing, composition, Enter and Backspace.

89. Marks Go's reader refuses.
    Each document that `src/lib-headless.ts`'s `parseMarkdown` answers, and each that `src/lib.ts`'s `parserCtx`, `setMarkdown` and `setDocumentJSON` read, goes through `withoutRefusedMarks` from `./editor/schema/refused-marks` inside the `withoutLeafMarks` of 41, so no text carries a mark its textblock does not allow or one whose attribute nests more arrays and objects than Go's reader admits; the comments beside each call, and `installSelfHealingParser`'s doc comment, say so.

90. `src/lib.ts` installs `copySelectionPlugin` from `./copy-selection`, the plugin that reads the browser selection before a read-only copy, right after `mathViewPlugin`.

91. A load that no Undo takes back.
    `src/lib.ts`'s `setMarkdown` and `setDocumentJSON` put their document in place through `loadDocument` from `./document-load`, legion's own, which empties both undo histories and keeps the load out of them, in place of dispatching the load themselves.
    `setMarkdown` takes `options` (`DocumentLoadOptions`, imported from the same module), whose `undoable` makes the load an undo step for a text the person chose, and the handle's doc comments on both say so.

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
A test-arm64 leg of ci.yaml runs the same command as Bazel target `//packages/proof-editor:check_copies`.

After an edit of a copy, of a kind above, run `bun run check:copies --update` in `packages/proof-editor`: it rewrites the diff of each record whose copy changed, keeps the record's header lines, and refuses a record whose header does not match the manifest.
The rewritten hunks are part of the change, for its review to read against the kinds above; a hunk of no kind above is a new kind, added to this page in the same change.

To hold a copy to a new revision of its source, put that revision's bytes in the copy's snapshots, and write the revision into its manifest entry and into the `# revision:` line of its record; then run `bun run check:copies --init`, which writes each snapshot's sha256 into the manifest, and then `bun run check:copies --update`.
A new copy is an entry of the manifest and its snapshots, whose sha256 and record the same two commands write.
