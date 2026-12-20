/**
 * Every Yjs write site of `src/`, which `scripts/check-live-writes.ts` (`bun run check:live-writes`)
 * holds to the code. A page may not create a block holding a content shape it reads
 * (`heldContentShape`), and Yjs cannot take a deletion back once it is integrated, so every local
 * write into a shared document is judged before it integrates (`lostHeldBlock`). Each site is
 * one of four kinds: a write on the live document, with the hook that judges it; a write on the
 * live document that no hook judges, with the reason and the row that holds it; a write on a copy,
 * which never reaches the live document; and an undo manager that writes nothing.
 */

/** A write site's key, and how many sites of `src/` have it. A write inside a transaction the
 *  rule finds is that transaction's, and has no key of its own. */
interface Site {
  /** The file, from `src/`. */
  readonly file: string;
  /** The declaration the write is in: a function, or a function a variable or a property holds, by
   *  its name; a class member as `Class.member`; `module` outside every one. */
  readonly declaration: string;
  /** `Y.applyUpdate`, `Y.applyUpdateV2`, `Y.transact`, `.transact` on a document, `.<method>` for
   *  a write method of a Yjs type, a writer of y-prosemirror by its name, `new <Class>` for an
   *  undo manager, or `super.undo` and `super.redo` in one. */
  readonly form: string;
  /** What the write writes, as the source spells it: the receiver, or the first argument. */
  readonly target: string;
  /** The origin argument as the source spells it, or "" where the write passes none. */
  readonly origin: string;
  readonly sites: number;
}

export type LiveWrite = Site &
  (
    | { readonly kind: "judged"; readonly hook: string }
    | { readonly kind: "unjudged"; readonly reason: string; readonly row: string }
    | { readonly kind: "copy"; readonly reason: string }
    | { readonly kind: "writes nothing"; readonly reason: string }
  );

const HOOK_U =
  "Hook U: EditorUndoManager.pop tries the item on a copy of the document (heldTrial) before super.undo or super.redo, and declines it whole where lostHeldBlock finds a held block lost";

const PROSEMIRROR_HOOK =
  "the ProseMirror hook: the reader's transaction passed keepHeldAndAskBlocks (declinesWidenedBlockEdit, lostHeldBlock) before it applied, and updateYFragment writes the editor's document it left";

const RESTORE_HOOK =
  "the restore: each row is applied to the scratch copy first, and parks unapplied where lostHeldBlock finds a held block of the copy lost";

export const LIVE_WRITES: readonly LiveWrite[] = [
  {
    file: "pending-sync.ts",
    declaration: "scratchOf",
    form: "Y.applyUpdate",
    target: "scratch",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "a fresh copy of the live document, which a row is judged on before the live document takes it",
  },
  {
    file: "pending-sync.ts",
    declaration: "addsParking",
    form: "Y.applyUpdate",
    target: "scratch",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "the restore's scratch copy (scratchOf), which takes an ordinary row to see whether it parks",
  },
  {
    file: "pending-sync.ts",
    declaration: "cutBack",
    form: "Y.applyUpdate",
    target: "copy",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "a gc: false copy of the document's state, read as a snapshot to cut a refusal's recovery row back",
  },
  {
    file: "pending-sync.ts",
    declaration: "cutBack",
    form: ".transact",
    target: "recovered",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "the document Y.createDocFromSnapshot makes of that copy, whose state is the recovery row's update",
  },
  {
    file: "pending-sync.ts",
    declaration: "admit",
    form: "Y.applyUpdate",
    target: "doc",
    origin: "CARRIED",
    sites: 1,
    kind: "judged",
    hook: "Hook C: admit applies each recovery kept in this tab's memory to a scratch copy first, and applies it to the live document only where lostHeldBlock finds no held block lost; one that loses one is kept in memory as a parked row",
  },
  {
    file: "pending-sync.ts",
    declaration: "admit",
    form: "Y.applyUpdate",
    target: "scratch",
    origin: "",
    sites: 2,
    kind: "copy",
    reason:
      "a scratch copy of the live document (scratchOf): Hook C's, which takes a recovery kept in this tab's memory, and the restore's, which takes a recovery row, each to see whether it loses a held block or parks",
  },
  {
    file: "pending-sync.ts",
    declaration: "takeIntoServerCopy",
    form: "Y.applyUpdate",
    target: "serverCopy",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "serverCopy, the document as the room last had it, which the backstop judges each outgoing frame against and which is never sent",
  },
  {
    file: "pending-sync.ts",
    declaration: "judgeBase",
    form: "Y.applyUpdate",
    target: "copy",
    origin: "",
    sites: 3,
    kind: "copy",
    reason:
      "a gc: false copy that takes serverCopy, the page's own structs the copy lacks and the bytes of this browser's unanswered edits and rows, which the backstop's base is written from and which is never sent",
  },
  {
    file: "pending-sync.ts",
    declaration: "judgeBase",
    form: "Y.applyUpdateV2",
    target: "base",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "the backstop's base, written from that copy with serverCopy's deletions, which takes the deletions serverCopy holds pending and is never sent",
  },
  {
    file: "pending-sync.ts",
    declaration: "losesOnServer",
    form: "Y.applyUpdate",
    target: "base",
    origin: "",
    sites: 2,
    kind: "copy",
    reason:
      "the backstop's base (judgeBase), which takes the outgoing updates in order so the backstop can judge each one, and is never sent",
  },
  {
    file: "pending-sync.ts",
    declaration: "admit",
    form: "Y.applyUpdate",
    target: "doc",
    origin: "RECOVERY",
    sites: 1,
    kind: "judged",
    hook: RESTORE_HOOK,
  },
  {
    file: "pending-sync.ts",
    declaration: "admit",
    form: "Y.applyUpdate",
    target: "doc",
    origin: "remoteOrigin",
    sites: 1,
    kind: "judged",
    hook: RESTORE_HOOK,
  },
  {
    file: "progressive-build.ts",
    declaration: "writableWindowOnto",
    form: ".insert",
    target: "fragment",
    origin: "",
    sites: 1,
    kind: "judged",
    hook: `${PROSEMIRROR_HOOK}, through this window, inside writeTheReadersEdits's transaction`,
  },
  {
    file: "progressive-build.ts",
    declaration: "writableWindowOnto",
    form: ".delete",
    target: "fragment",
    origin: "",
    sites: 1,
    kind: "judged",
    hook: `${PROSEMIRROR_HOOK}, through this window, inside writeTheReadersEdits's transaction`,
  },
  {
    file: "progressive-build.ts",
    declaration: "convert",
    form: ".transact",
    target: "ydoc",
    origin: "ySyncPluginKey",
    sites: 1,
    kind: "unjudged",
    reason:
      "the conversion of a batch's blocks writes only y-prosemirror's repair of a node it cannot build (createNodeFromYElement), and the editor builds every node the held rule keeps: the two rules differ only for a child outside the block group, which no writer can put in a typed block",
    row: "tests/content-shapes.test.ts, '<file>: a block received from Yjs survives in the view and in Yjs' for each corpus file, with its control n-c2 (read relaxation off)",
  },
  {
    file: "progressive-build.ts",
    declaration: "writeTheReadersEdits",
    form: ".transact",
    target: "ydoc",
    origin: "ySyncPluginKey",
    sites: 1,
    kind: "judged",
    hook: PROSEMIRROR_HOOK,
  },
  {
    file: "shared-undo.ts",
    declaration: "EditorUndoManager.pop",
    form: "super.undo",
    target: "super",
    origin: "",
    sites: 1,
    kind: "judged",
    hook: HOOK_U,
  },
  {
    file: "shared-undo.ts",
    declaration: "EditorUndoManager.pop",
    form: "super.redo",
    target: "super",
    origin: "",
    sites: 1,
    kind: "judged",
    hook: HOOK_U,
  },
  {
    file: "shared-undo.ts",
    declaration: "EditorUndoManager.heldTrial",
    form: "Y.applyUpdate",
    target: "copy",
    origin: "",
    sites: 1,
    kind: "copy",
    reason: "Hook U's trial copy, a gc: false document holding the live state",
  },
  {
    file: "shared-undo.ts",
    declaration: "carryRedoneLinks",
    form: ".transact",
    target: "copy",
    origin: "",
    sites: 1,
    kind: "copy",
    reason: "Hook U's trial copy, onto which the live items' redone links are carried",
  },
  {
    file: "shared-undo.ts",
    declaration: "EditorUndoManager.heldTrial",
    form: "new UndoManager",
    target: "copy.getXmlFragment(Y.findRootTypeKey(this.fragment))",
    origin: "",
    sites: 1,
    kind: "copy",
    reason:
      "the trial manager over Hook U's trial copy, whose Undo or Redo of the isolated item writes only the copy",
  },
  {
    file: "shared-undo.ts",
    declaration: "startSharedUndo",
    form: "new EditorUndoManager",
    target: "view",
    origin: "",
    sites: 1,
    kind: "judged",
    hook: HOOK_U,
  },
  {
    file: "shared-undo.ts",
    declaration: "connectWithLocalUndo",
    form: "new UndoManager",
    target: "fragment",
    origin: "",
    sites: 1,
    kind: "writes nothing",
    reason:
      "captureTransaction answers false, so its stacks stay empty and its Undo and Redo write nothing: a local-undo editor's history is prosemirror-history's, whose transactions the ProseMirror hook judges",
  },
];
