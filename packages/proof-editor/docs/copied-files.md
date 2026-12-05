# Edits allowed in a copied file

A file under `src/` is a copy when the `sjawhar/proof-sdk` fork's commit 24a5fc94915cda5704897c497af6312c140db40d holds it at the same path; `src/directive-factories.ts` and `src/html-flow.ts` are copies from micromark (below), and the rest are legion's own.
That commit stays the audit source when the upstream pin (`docs/upstream.md`) moves.
The copies and the generated `upstream/` keep their MIT license (`LICENSE`); legion's own files, `scripts/` and `tests/` are Apache-2.0.

A file copied from the fork differs from its counterpart only by the kinds of edit below, and by no others.
Diff it against `jj --ignore-working-copy -R <proof-sdk> file show -r 24a5fc94 root:src/<file>`: every line that differs is one of these kinds.
Biome's formatter, linter and `assist` are off over the copies, in the first override of the root `biome.json`, so that this diff stays readable; an editor that organizes imports on save still reorders them.

1. The import specifiers of upstream modules.

2. `bun test` registration in the copied suites: `src/tests/harness.ts` replaces each file's own `test()` tally and its `process.exit` tail.

3. `src/tests/headless-no-dom.test.ts` imports `../lib-headless.js` in place of the fork's built `dist/headless.js`; its banner, the comment beside that import and the case's name follow.

4. `src/editor/schema/block-ids.ts` extends the upstream code-block and frontmatter schemas itself (`codeBlockSchemaExt`, `frontmatterSchema`) and reads `withDomAttributes` from `./dom-attributes`.

5. `src/editor/schema/block-ids.ts`'s default id generator is `uuidV4` from `./uuid`, in place of `crypto.randomUUID`.

6. The copy-attributes fix in `src/block-schema.ts` and `src/tests/block-schema.test.ts`: `typedBlockSpec` moved out of `blockSchemaPlugins`'s `$nodeSchema` callback and exported, `attributeText` lifted out of `markdownAttrs`, the new `domAttributeName`, `domAttrs` and `parsedDomAttrs`, the parse rule's `getAttrs` and `contentElement`, the `withDomAttributes` wrapper on `toDOM`, and the suite's cases for all of it.

7. `src/lib.ts` installs its peer cursors through `collabCursorPlugin` from `./collab-cursor-plugin` instead of calling `yCursorPlugin` itself.
    It builds the editor a batch of top-level blocks at a time through `./progressive-build`: `constructProofEditor` builds it hidden and empty, its construction's `bind` fills it, `createProofEditor` runs the two back to back, and the options and handle members that build needs (`beforeBuild`, `betweenBatches`, `onBatch`, `reveal`) are new; the peer cursors go in a task of their own once the binding has adopted the build.
    Right after the view exists it puts the editable in the box of `./view-container` (`keepTheEditableInItsBox`), so a change of the plugin set leaves the editable, and the reader's focus, where they are.

8. `src/lib.ts` installs `trailingNewlineInputPlugin` from `./trailing-newline-input`.

9. `src/lib.ts` installs `recordMarkHistoryPlugin` from `./record-mark-history`.

10. `src/lib.ts` routes `removeMark` and the new `retypeMark` through `./record-mark-retype`.

11. `src/lib.ts` installs `editorHighlightsPlugin`, routes `setActiveMarks`, `setActiveBlocks`, the pulses of `focusMark` and `focusBlock`, and the handle's new `setBlockMarks` through `./editor-highlights`, and re-exports its `BlockMark`.

12. `src/lib.ts` installs `editorChangeDecorationsPlugin`, routes the handle's new `setChangeDecorations` through `./editor-change-decorations`, and re-exports its `ChangeDecorations`, `TextDecoration` and `BlockWidget`.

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

18. `src/block-schema.ts` exports `typedBlockRefusal`, the refusal `visit` throws, and `src/lib-headless.ts`'s `readOnly` option installs `remarkReadOnlyDirectives` from `./read-only-directives` in place of `remarkTypedBlocks`.

19. `src/lib-headless.ts` takes `renderBlock` and passes it to `blockSchemaPlugins`, as `src/lib.ts` does, and re-exports `HostBlockRenderer`, with the case in `src/tests/block-schema.test.ts` that a host drawing keeps the block's copy attributes.

20. `src/block-schema.ts`'s `remarkTypedBlocks` reads its source through `markdownSource` from `./typed-block-drawing`, and `src/lib-headless.ts`'s default branch installs `remarkUnfitTypedBlocks` after `remarkTypedBlocks`.

21. Asks whose content breaks the ask's rule.
    `src/lib.ts` installs `liveTypedBlocksRemarkPlugin` from `./read-only-directives` after the mark plugins in place of `typedBlockRemarkPlugin`, calls `relaxAskContentCheck(schema)` from `./ask-content` before it binds the shared document, and installs that module's `brokenAskInputGuards` (`view.setProps(brokenAskInputGuards)`) and `keepUnselectedAskBlocks` (`.use(keepUnselectedAskBlocks)`).
    `src/lib-headless.ts` calls `relaxAskContentCheck` after building its schema, and its `parseMarkdown` and `readOnly` comments name the live editor's step.
    `src/lib-remark-directive-plugin.ts` drops `typedBlockRemarkPlugin`.
    `src/typed-block-commands.ts`'s `retype` and `canRetype` require the typed node's content to match the body, so a block is never retyped into an ask it cannot be.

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

29. `src/lib-headless.ts`'s parse processor installs `remarkKeepAddressesWhole` from `./whole-addresses` right after `remarkGfm`, and then `remarkWholeEmailLinks` from `./whole-email-links`, and `src/lib.ts` installs that first module's `libraryRemarkKeepAddressesWholePlugin` right after `gfm`, and then the second's `libraryRemarkWholeEmailLinksPlugin`, each with a comment saying why, so a bare `dispatch://` address is read whole, and an email address is linked whole or not at all, by the headless engine and by the live editor's paste and `setMarkdown`, as Go's reader reads both.

30. Annotations, casts and assertions that make a file type-check, each of which erases before runtime.

31. `src/lib.ts` uses `dispatchLinkSchema` from `./dispatch-links` right before the commonmark preset, and `src/lib-headless.ts` puts `...dispatchLinkSchema` first in its schema plugins and runs each plugin once, at its first place (`new Set(plugins)`), each with a comment saying why, so `link` is the schemas' first mark and a link whose words hold a mark is drawn as one anchor that holds them.
    `src/dispatch-links.ts`'s `dispatchLinkSchema` is the commonmark preset's `linkSchema` extended (`extendSchema`) with an HTML reading that takes a link's target from `data-dispatch-href`, then `data-dispatch-ref`, then `href`, so a Dispatch link pasted as HTML from a page Dispatch drew keeps its target, which the module's doc comment says; its `withDispatchLinkSchema` puts it in the preset's own place in what each file installs (`commonmark`, the preset's `schema`).

32. `src/lib-headless.ts`'s markdown writer (`serializeProcessor`) installs `remarkWithoutEmptyTexts` from `./without-empty-texts` after `remarkStringify`, with a comment saying why, so the headless engine writes a link that opens a marked run back as the same words.

33. `src/lib.ts` calls `configureListTab` from `./list-tab` beside `configureDispatchLinks` to remove only Tab and Shift-Tab from the commonmark preset's `listItemKeymap`, and installs `listTabPlugin` after the reference picker.

34. `src/lib.ts` installs `keepLineBreakTags` right after the commonmark preset: in `remarkPluginsCtx` it puts in the place of the reader of the preset's `remarkPreserveEmptyLinePlugin`, which stays registered, one that drops a `<br>` only where it is its paragraph's only child (`dropEmptyLineTags`), so a `<br>` inside a line reads in a paste, an accepted suggestion and `setMarkdown` as the headless engine and Go's reader read it; `setMarkdown`'s comment says so.

35. `src/lib.ts` installs the clipboard patch's `pasteDefaultAttrsCtx` after `clipboard` and, with a block schema, sets it to the attributes that schema marks `server` (`serverAttributes`), so a paste of text holds each at its default, as an upload of the same text stores it.

36. The editor's property of a person's transaction (INFRA-4848, R1).
    `src/lib.ts` installs `typedEmailLinksPlugin` from `./typed-email-links` after `keepLineBreakTags` (right after `typedLeafMarksPlugin`, item 37), after the link schema and `configureDispatchLinks`, with a comment saying why, so the live editor keeps the links on email addresses in the textblocks each person's transaction touches; `src/lib-headless.ts` does not, since the headless engine takes no person's transaction.
    `setMarkdown` and `setDocumentJSON` put that module's load meta (`typedEmailLinksKey`, `LOAD`) on the transaction they dispatch, each with a comment saying why, so a load changes no word.

37. A person's marks and redo key (INFRA-4848, R4).
    `src/lib.ts` installs `typedLeafMarksPlugin` from `./typed-leaf-marks` right after `keepLineBreakTags` and before `typedEmailLinksPlugin`, which reads each transaction's words in the document with those marks taken off, and `redoKey` from `./redo-key` right after `history`, each with a comment saying why, so a person's transaction marks text alone, never an inline node that is not text, the redo key redoes the last undo, whichever undo history took it, and a press of the redo key with nothing left to redo changes nothing.
    `src/dispatch-action-bar.ts`'s `offersActions` offers nothing for a range that holds no text (`holdsText`, imported from `./typed-leaf-marks`), and `ActionBarController.act` asks it for every view, editable or not, so a comment, suggestion or ask over an image or a footnote reference alone is refused as over an empty range; the comments of `offersActions`, `act` and `commentOnSelection` say so.
    `src/tests/dispatch-action-bar-position.test.ts`'s view double's document declares `nodesBetween`, which reports text, with a comment saying why.

## The two micromark copies

`src/directive-factories.ts` and `src/html-flow.ts` have no counterpart in the fork.
Each function of `src/directive-factories.ts` differs from its source in micromark-extension-directive 4.0.0 (`node_modules/.bun/micromark-extension-directive@4.0.0` at the repository root, or the package's npm tarball) by the join and the type annotations and casts alone.
`src/html-flow.ts` differs from `node_modules/.bun/micromark-core-commonmark@2.0.3/node_modules/micromark-core-commonmark/dev/lib/html-flow.js` by the construct's name, the one line its notice quotes, the import of `blankLine` from the package rather than a copy of it, and the type annotations alone.
