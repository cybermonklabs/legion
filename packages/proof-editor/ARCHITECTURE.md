# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor, on Milkdown, ProseMirror and Yjs.
The Dispatch web app draws and edits documents with it, and the server's Go document parser is tested against how it reads them.
Part of `src/` is copied, from the `sjawhar/proof-sdk` fork and from micromark (`docs/copied-files.md`); the rest is legion's own.
`AGENTS.md` says how to work in it.

## Entries

`package.json`'s `exports` splits the package so that a host loads only what a view needs:

- The editor (`.`): editing, with marks, typed blocks and collaboration.

- The display view (`./display`): draws a shown document with no editor and no collaboration library.

- The live transport (`./transport`): the Yjs document, the Hocuspocus connection and the unsent edits, a chunk that loads with the first document that connects.

- The store of unsent edits alone (`./pending-store`), with no Yjs, which the web app's Inbox line reads.

- The promises over IndexedDB's requests and transactions (`./indexed-db`), which the store of unsent edits and the web app's kept upload files share.

- The headless engine (`./headless`): parse and serialize with no DOM, for the web app's Markdown rendering and the Go parser's fixture generator.

- The undo history of a native text box (`./textarea-history`), which the web app's textareas keep in place of the browser's: prosemirror-history over a state that mirrors the box's text, and the key rule by which both a box and the editor read Undo and Redo.
  It loads neither prosemirror-view nor Milkdown nor Yjs, which `.` loads, so a textarea takes it with no editor and no collaboration library.

- Smaller entries, each for one need: `./roots` loads no library, `./testing` serves a host's tests, and `./sync-wire` is JavaScript, since the browser suite's Node strips no types under `node_modules`.

## Invariants

- Edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs; put new behaviour in a module of legion's own that the copy imports.
  `bun run check:copies` holds each copy to its recorded difference from its source.

- The live editor and the headless engine take their remark plugins from one list (`src/remark-plugins.ts`), so a body reads alike wherever it is parsed.

- The Go parser's fixtures (`packages/envoy/internal/dispatch/pmdoc/gen`) are made with the headless engine, so the server reads a document as the browser does; a bound both enforce changes on both sides (`AGENTS.md`).

- The typed-block grammar's types come from `@legion/contracts`, whose `schemas/block-schema.schema.json` the server shares; the editor declares none of its own.

- A module that acts when it loads joins `sideEffects` in `package.json`: a bundler drops every other module a page does not reach.

- The web app reaches the editor stack only through this package's `exports`, writes no class into the editor's DOM, and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

- When another writer replaces the element that holds text a page typed (a header-row delete, a Tab or Shift-Tab, a list-type replace, an API move of a list item), only that page writes the text back: it finds the new element by the replaced element's block ID and carries its own runs the other writer had not seen, never another writer's.
  So the carry rests on the server keeping a list item's block ID through a list-type replace and writing an API move of a list item as a cut and a paste (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); a server write that gives the item a fresh ID leaves the page no target, and its text is lost.

- The carry is one undo step of the page that typed; the deletes that keep a page's deliberate delete deleted, and the yield of a doubled header promotion, remove Yjs items by ID outside both undo histories, so neither writer's Undo brings back what they removed.
  The page tries each plan's write alone before it writes the plans of a microtask together, so a plan the editor refuses drops alone and the rest stay one step.
  It writes no carried content from the moment the view misses the redraw of a change the binding did not write, as where the selection y-prosemirror restores cannot be made, until it draws a later one: y-prosemirror rewrites its mapping before it redraws, and each dispatch has it write the whole view, so any write would put that stale document back over the change, while a later redraw draws every block again from that mapping.

- The log of a page's deliberate deletes places each deleted character between two neighbours it keeps visible: after every transaction that changes a textblock holding a logged character, the page's or another writer's, each neighbour is the textblock's start or end, or a character or inline node visible then that no compensating delete waits for.
  Two kinds of the editor's own writes are none of the page's, and the log reads their deletes as another writer's: the editor's repair, a transaction with y-prosemirror's origin and no `addToHistory` meta (`isEditorRepair`), as where y-prosemirror deletes an element the schema refuses; and a write the binding's redraw begins inside its mutex, as where it merges two texts.
  The repair reads so whether the progressive build draws the element before the binding adopts the document, in a batch or in a change another writer made, or the binding redraws it after.
  A delete of a neighbour hands over the nearest token past it that the transaction kept or wrote again, the latter as its new item, and y-prosemirror's rewrite of a neighbour, when an inline node splits or merges two texts, hands over the new item.
  Where the neighbour that the entry's place is read from is deleted and hands over such a rewrite, the entry retires and the character comes back, as with no log, since its place beside the rewritten text is unknown.
  A character the transaction wrote again is one deleted in it with the same content and marks between the same neighbours; where equal characters leave open which deleted one it wrote again, a deleted character it may have written again is not logged, and an entry the possible pairings place at different neighbours retires, so each comes back, as with no log.
  The log also keeps, for 60 s, each format item the page's own transaction removed from a textblock holding a logged character, so the planner reads such an item that Yjs collected as a format item; one the log no longer holds reads as a character it cannot name, which can only leave a deleted character unplaced.
  Every placement of a logged character in the copy rests on causal delivery: its one exact embedding into the page's element, the copy's order, the window's count rule, which checks no evidence and decides alone wherever the page builds no members, and the swapped-pair test.
  So does the test that a page's own inline node is one the copy cannot hold, which then carries it at the one place the copy leaves.
  That test holds a token of the copy to the page's element only where the page proves the replacing frame wrote it in one copy run, each item right after the one before back to the element that holds the block ID, inside the clocks that end right before that element's first attribute written after its children, as Yjs and the server's writer set an element's attributes after its children; every other token of the replacer's stands free, which can withdraw an absence but never show one.
  The carry writes such a node whatever the boundary, as it writes a character above the boundary, and the page reads a token that the frame of the copy deletes as live, so a token of the typist comes back where its delete reaches the page in one frame with the copy and was made by the replacing writer, or by another writer, either in a way she saw or of a token she never had: the copy lacks what she held and deleted as it lacks what she never had.

- With each frame it applies, the page's connection hands the carry's planner the items that the delete set of the frame's own bytes names, read before the page applies them; for a reconnect's answer that the carry reads in one frame, it hands those of every message so far.
  A token of the copy that reaches the page collected has lost its content, so it could stand for any letter of the page's, and the carry pairs it only with a letter that delete set names: only a letter the frame's writer deleted can be one she had.
  The transaction's own delete set cannot tell this, since Yjs adds to it every child of an element the frame deletes, so it names a letter the replacing writer never had as it names one she deleted with her element.
  A room that re-encodes a frame names every child it held of an element the frame deletes, so a letter of the page's that the room held when the frame came reads as one she had, and is lost, as with no carry.
  A transaction that applies no frame of the connection hands the planner no delete set, and there a collected token can stand for any letter of the page's.
  The page reads that delete set with a reader of its own over Yjs's first update encoding, since yjs exports no reader of an update's delete set alone and its full decode builds every struct, which for a large answer costs the carry's time bound.
  The reader reads the encoding as Yjs's apply reads it, since it reads what the applied frame deleted, and leaves to `Y.decodeUpdate` any struct or content kind it does not know and any bytes it cannot read.
  Such bytes can apply, as Yjs integrates a frame's structs before it reads its delete set, and then the page carries nothing for them: the reader throws a plain error, never the `RangeError` on which the plan takes the alignment's fallback, so the plan throws.
  The series keeps each message's update before Yjs applies it, and a whole reading merges them all, so a message Yjs refuses can still name a delete for a later message's check, and a message whose update does not read makes the check of every later whole reading throw.
  A message whose update field does not read from its frame still counts for the series and its join window by its kind, with no update kept: Yjs runs no transaction for it, so the series counts it once the provider's apply of it returns, and where it is the last part, ends there.
  The rows of `tests/update-deletes.test.ts` compare the reader with Yjs's decode on seeded updates of every kind the editor writes and on corrupted bytes, and with Yjs's apply where the two part, which binds it to them.
  The reader mirrors the encoding of yjs 13.6, so a yjs upgrade must keep those rows passing (`docs/upstream.md`).

- A reconnect's state answer reaches the page as ygo cuts it into a series: Updates that each integrate on their own, then the SyncStep2 that ends it; a client's deletes ride with its structs, and the deletes of a client with no new structs come after every struct, so the copy can come in one message and the delete of the element it replaces in a later one.
  The server marks where its answer starts: it writes a Hocuspocus Stateless message whose payload is `DOCUMENT_ANSWER_START_MESSAGE` (`@legion/contracts/dispatch-api-limits`, generated into Go as `contracts.DocumentAnswerStartMessage`) first in its answer to the page's SyncStep1, in the same write as the answer's parts, so nothing comes between the marker and the first part.
  The page's connection (`src/transport.ts`) begins the series there (`src/answer-series.ts`), and the series records what each of its messages added and deleted, and with a message other than its last what the format cleanup Yjs runs after it deleted, since the answer in one frame runs no cleanup before the carry reads it.
  The host hands the connection's series to the editor it draws over the connection's document (`DocumentConnection.answerSeries`, `CreateProofEditorOptions.answerSeries`); an editor given none plans each message as its own frame.
  A marker counts only while the page's SyncStep1 on its socket is unanswered, since a server of the release before relays any peer's stateless message: a copy of a marker that reaches the page after its answer begins nothing, where it would read the connection's later live frames as parts of one answer.
  It ends at the first of three: its last part, the SyncStep2, once applied; the page's next SyncStep1; the close of the socket it came on.
  The open of the page's next socket stands for that close where it comes first, as where the provider replaces a socket it found silent before that socket's close event, for the series and for the record below alike, and the late close then ends nothing.

- ygo joins the page's socket to the room's broadcasts as it opens, so another writer's live Update can reach the page before the answer that brings what it was built on, and read alone it can carry back a letter the page holds that its writer deleted before she made it.
  So the page holds every sync Update of a socket unapplied from the socket's open, the join window; one held before the page's SyncStep1 stays out of the state vector it sends, so the answer brings it.
  The window ends at the marker on that socket, at that socket's close, at the open of the page's next socket, and, where no marker comes, at the answer's SyncStep2, or 10 s after the page's SyncStep1 where neither a marker nor a SyncStep2 came.
  After a marker the series reads the answer, and once its last part has applied and that part's carry has been written, the page applies the held frames in the order they came, each read alone: one the room applied before it encoded the answer integrates nothing, and one it applied after comes after the answer, when the page holds everything it was built on, since ygo broadcasts in order; so the window reads as the answer in one frame.
  At an unmarked SyncStep2, or at the bound, the page applies the held frames, an unmarked answer's own parts among them, and then that SyncStep2, each read alone, and the carry plans nothing for an element one of them deletes, which then reads as with no carry: the page cannot tell an unmarked answer's parts from live Updates, nor what each was built on, so the page's offline typing in an element such an answer replaces is lost, as with no carry.
  After the bound the page holds none of that socket's Updates, so another writer's edits show at once, but it reads each alone in the same way until that socket's marker or SyncStep2, its close, the next open or the page's close, since a replacement that comes then can still reach the page before the answer that brings what it was built on.
  Every other end drops the held frames: the socket's close, the next open, the series' other ends and the page's close; the page never applied them, so the next answer brings each, after its base, from the server that then serves the page.
  The bound rests on `packages/envoy/internal/dispatch/docs/answer_latency_measure_test.go`, which measures the server side on loopback, one joining page at a time on a freshly seeded document, with three writers connected, one to three of them typing.
  On a build Job of 8 CPUs under gVisor, 462 reconnects of documents up to the 1 MiB cap, from empty and stale state vectors, each got the answer-start marker at most 26.2 ms after the page's SyncStep1, and the answer's SyncStep2 at most 2.47 s after it.
  That 2.47 s was one answer of 1,200 large empty-state answers over eight such runs, and no other passed 221 ms.
  10 s is over 380 times the first and over four times the second, and a third of the 30 s after which the provider closes a silent socket.
  On a real link an unmarked answer's whole transfer counts toward the bound too, so a large answer on a slow link can pass it; a marked answer stops it at its marker, which comes first.
  Past the bound each frame the page applies, until the marker or the SyncStep2, reads with no carry for an element it deletes, never worse than with no carry, apart from a copy of a peer's marker that a server of the release before relays (below).
  A marked answer that comes after the bound reads as its series: only the frames the page applied between the bound and that marker read with no carry, and the series answers for a copy one of them brought (below).
  The bound covers every replaced element, header rows and retyped lists included.

- The marker is an interface between the server and the page: a server process that writes no marker starts no series, so a page of this release that reconnects to one holds that answer to its SyncStep2 and reads it as above, and a page of the release before it ignores the marker, as its stateless handler reads only refusals.
  A copy of a peer's marker that a server of the release before relays still counts where it reaches the page while its SyncStep1 on that socket is unanswered, up to that answer's SyncStep2, before or after the bound: it begins a series that reads that socket's later live Updates and the answer's later parts as parts of one answer, so a character the replacing writer saw and deleted can come back, a character or a line break can read twice or more, and the frames the page held wait until that answer ends or the socket closes, worse than with no carry.
  No client of the product sends a marker, so this needs a client, such as a read-only one, that sends one on purpose while a process of the release before serves.
  Read alone, a message that deletes an element whose copy an earlier message brought names no replacer, and would read every character of the page's as one the copy's writer never had, so a character she saw and deleted would come back, worse than with no carry: from the page's SyncStep1 until a marker, the series records what the messages of the connection add up to the answer's SyncStep2, or, where the socket closes first, up to the next answer's, and the carry plans nothing for an element whose copy one of them brought, so that element reads as with no carry, whenever its delete comes, in each reading that does not hold that copy, a message read alone or a series read as one frame (below).
  Inside the window, and after the bound until the marker or SyncStep2, those messages already read with no carry for an element they delete; the record decides past them, for a live message after that SyncStep2, and for the series a later marker begins.
  Such a copy is one that answer created: an element that held a block id of its own, which the deleting message replaces with the replaced element's, as a header-row promotion does, is that message's own copy, so the carry of a live header-row delete in a table such an answer brought stands.
  A header-row promotion inside an unmarked answer carries nothing: the window reads it with no carry, and beneath that ygo's cut brings its block-ID write on the header row in an earlier message than the delete of the body row, whose message then reads the header row as that earlier message's copy.
  An element an earlier message brought with no block id is that earlier message's copy, though the deleting message gives it its first: Yjs writes an element's attributes after its children, so an answer cut by size can bring the element in one message and its block id in a later one.
  The record stops growing at that SyncStep2, and answers for what it holds until the next marker, the page's next SyncStep1 or the page's close; after a socket that closed before the SyncStep2 the next record goes on from the dropped one.
  At a marker, the dropped record, and what that socket's frames added before the marker, which only frames applied after the bound can, answer until the series that marker begins ends, or, where that series' socket closes before its last part, a close before any part included, they wait with the kept set below and end with it.
  A copy that a live message brings after that SyncStep2 is no part of the record, so a live edit that replaces such an element, whole or with the copy before the delete, is carried as ever.

- In a message that deletes an element whose live twin the series wrote a block ID on, the carry reads what the series' messages added and deleted as added and deleted by that message, and Yjs collects nothing that a message before the last, or the format cleanup recorded with it, deleted, so it plans as from the answer in one frame; the page's own clients keep their clocks, so what the page wrote between two messages reads as before it.
  The series lets Yjs collect that content as it ends, but for a format cleanup that the pending sync keeps as an unanswered edit of the page: a refusal takes that cleanup back with what it deleted, so the sync lets it go once the server answers it, which ygo does only after the series' SyncStep2.
  Every later message whose view replaces that element reads as one frame again, and carries nothing a second time: the page's own clients keep their clocks in the view, so what the carry already wrote reads as in the copy before it, and the plan finds nothing the copy lacks; so an answer cut by size whose first message holds a whole replacement is carried once, and so is a block replaced twice in one series, whose second replacement leaves the first twin out of the view, since that twin was never visible before it.
  An answer cut by size can bring the delete before the copy: the page reads that message as a cut and keeps its pending record, and the message that brings the copy, read with the series, replaces the element and takes the record in that replacement, so the record carries nothing a second time.
  The deletion log reads the series as one frame too: it holds back what it records of each message until the message the carry reads with the series, the last part, or the series' end, whichever comes first, and then records them once, after that plan; the page's own transactions record as they come.

- A socket that drops mid-series ends the series, but what it recorded came only from messages it read as its answer's, so the page keeps that set, closed, for the next marked series, which begins with it and goes on from it: the delete the next answer brings reads with the copy the dropped one brought, as from the answer in one frame, and the log holds back its record until then.
  The kept set waits for that marker and ends at it, at the SyncStep2 of an answer that came with no marker, and at the page's close; a second drop before any marker leaves it waiting.
  The carry plans nothing for an element whose copy the kept set, or a message of the series that begins with it, brought, while the set waits and through that series, in each reading that does not hold that copy, so that element reads with no carry, as under an answer that came with no marker: a message it reads alone, which its series does not join to the copy, and a reading of the series as one frame from which another writer's live Update parts that copy, whatever else the message replaces.
  An element whose copy a reading of the series as one frame holds reads as that frame.
  The next series' end drops what it began with; only a socket that drops before that series' last part keeps it again, with what that series recorded, for the series after, so it is never read past the first answer that ends otherwise.
  A live Update that reaches the page in the next socket's window waits there, so the next marked answer reads with the kept set as one frame, and one the dropped socket's window held is dropped with it, so the next answer brings it.
  An answer that ygo drops for an undecodable SyncStep1 of the page's own, which a Yjs-written SyncStep1 never is, writes no marker and no SyncStep2, so it runs in no series, and from the bound the page reads each frame of that socket alone until its close or the next open.
  A struct of the series that Yjs merged into an older one after its message reads as older.

- A path that delivers a replacement before an update it was built on, today one process's fan-out and a browser's relay against a batch the room applied but has not sent, can bring the copy without that update.
  The relay-race guard reads this: the page records what Yjs holds parked before each frame from another writer, and where the frame adds to what is parked, it withholds that frame's placements alone, for every element the frame replaced, whatever element the update it lacks touches: the carry places no logged character, and reads none of the page's inline nodes as one the copy cannot hold, so such a node stays in the alignment and can still be written: it pairs with an equal node of the copy, or, where nothing pairs with it, it is carried at its anchor only above the boundary.
  A move in two transactions whose cut's frame adds to what is parked withholds its paste's placements too, since the paste's frame adds nothing to it; so does a replacement in one transaction whose copy waits in Yjs for what it was built on, since the page reads its frame as a cut and the frame that brings the copy as its paste.
  The withheld placements give the result with no carry: the relay race's wrong delete of another writer's letter and its doubled or misplaced inline node read as with no carry wherever the frame, or a move's cut, adds to what is parked.
  The page's own text still carries, so the comeback after the copy and the letter in the wrong place below happen whether or not the guard acts.
  The guard costs two placements the carry would make right, each then read as with no carry: a delete of the page's that the copy lets it place right, as where the copy was made before the page's delete reached its writer, is lost; and an inline node of the typist's that the copy cannot hold is lost; both also on causal delivery, where a room that parks a delete or a struct hands it to the page in its answer, which then adds to what the page parks for a reason that has nothing to do with the copy.
  A room of the previous release that is behind or loading is not guarded: it parks the delete of an update it lacks and sends the copy without it, so the frame adds nothing to what the page parks and the guard does not act, and the wrong delete and the doubled break stand.
  The guard sees no missed update that adds nothing to what is parked, a delete or an insert the server already deleted, and such an update can give the comeback after the copy, the wrong delete of another writer's letter, the page's hard break written twice, or a letter of the typist's in the wrong place.
  In the comeback, a character or inline node of the page's that, before her copy, the replacing writer deleted, or another writer deleted in a way she saw or while she never had it, comes back, since that late delete removes the original, not the carried one.
  A character or inline node of the typist that the replacing writer never had comes back where another writer deletes it while the replacement is made and that delete reaches the page after the copy, since the late delete removes the original, not the carried one.

- Beside the second case, the late delete, and the relay race's comeback after the copy, wrong delete of another writer's letter, hard break written twice and letter of the typist's in the wrong place above, the spec's decisions name these results of the carry and the deletion log as worse than with no carry, and rows of the carry's tests pin each.
  The first case: a character a third writer typed beside the typist's equal one appears twice.
  The third case: a copied character appears twice.
  The thirteenth case: a character an editor rewrite wrote again reads twice, and so does one a third writer typed or pasted over; where two typists' pages each carry their own stand-in for a letter the other's copy holds, the letter can read twice, one extra copy for each such letter.
  The eighth case: the page deletes a character the replacing writer typed after her copy, equal to one the typist deleted less than 60 s before, only at the end of a text, and, in its second form, a character the replacing writer typed before her structural edit at the place of a character of her own look that the typist deleted.
  The paste bound: within 60 s of a deliberate delete of a list item or a row, a paste of that element, copied before the delete, is deleted, apart from the two cases the bound names; inside a paste that it leaves standing, worse than with no carry, the page deletes the copies of the items it deleted, but for one that holds a list item or row whose block ID the log does not hold.
  The restore limit: a character the typist's Undo restored is lost where a third writer deleted it from a view without the delete and the Undo.
  The format cleanup: another page's Yjs format cleanup, which removes a format item that changes nothing, can leave a character in a look that nobody typed; it touches only marks and authorship.
  The fallback in the fourth bound: in an element that takes the alignment's fallback, a character of the page's own that the copy also holds can read twice, unless its marks name its author and the copy holds a letter of its look beyond those the element's letters account for, and a character, a checked state or a block that the replacing writer deleted or changed can come back; and it carries the page's own items to the start of the target, off their place, where with no carry they are lost.

- The spec's decisions also name these places and looks of carried characters, and these results of other deliveries, as worse than with no carry, and rows of the carry's tests pin each.
  The eleventh case: the page writes its second hard break one letter off its place, where with no carry it is lost.
  The equal-run family: a carried hard break or character can stand at another place inside a run of equal characters, where with no carry it is lost; and where the page deletes the copy of the replacing writer's character in place of the copy of an equal adjacent character the typist deleted, the character left can show another look than the same edits with no replacement give it.
  A carried character written right before an equal character of the copy can take that character's look, since y-prosemirror sets looks by place.
  The third-writer and Undo family: a hard break the page carries can stand one letter off its place, and a character it carries can stand away from its place among the characters that the third writer or the Undo edited, where with no carry they are lost.
  A carried item beside characters that an editor rewrite wrote again or an Undo restored can stand on either side of them, within that stretch, where with no carry it is lost.
  The fourth case's rest: the page carries the typist's later characters right after the copy of the character the fourth case matched, wherever that copy stands, so a character of the replacing writer beside it can stand on the other side of them than the same edits with no replacement give, where with no carry they are lost.
  A character that the typist deleted and restored with Undo, beside an equal character the replacing writer typed before it, reads twice: once where it stands with no carry and once where the same edits with no replacement show it.
  The earlier frame: where a live frame of the replacing writer reaches the page before her move, a carried node follows her earlier letter, off its place, where with no carry it is lost.
  The two header-row deletes: where another writer types, at the very place a racing promotion inserts its run, letters that begin with a promoter's own run, that promoter takes them for the other promotion's run and, where the typist's client is the higher, deletes as many of them as its own run holds.
  The previous release: on one of its processes an API write keeps no commit order, so a page can bring a deleted character or inline node back after the copy, as in the relay race, until no process of the previous release serves; the guard above reads the wrong delete and the doubled break there as with no carry wherever the frame adds to what is parked, but not where a room of that release is behind or loading, which parks the delete of an update it lacks and sends the copy without it.
  On such a process a copy of a peer's marker that a client sends on purpose can bring back a character the replacing writer saw and deleted, or read a character or a line break twice or more (the marker's item above).

- A host counts the page's compensating deletes of another writer's character or pasted item, its alignment fallbacks, and each reading it makes with no carry, through the reporter it passes the editor (`deliberateDeleteReporter`).
  A reading with no carry is a reconnect's join window that the answer bound or an answer with no answer-start marker ends, reported once for each window, where a frame the window read alone deleted an element the carry would have planned for, or where a later reading's earlier-copy rule left such an element with no carry because a frame of the window brought its copy; or a transaction whose placements the relay-race guard withholds, reported once for each such transaction.
  The case of a window is the cause in force when its frame was applied: a copy applied after the bound is `answer-bound`, even where its answer later drops.
  The editor asks `enabled()` before it reads anything for a report, and when it is false it builds and tests nothing: no test of what a frame read alone or a later reading deleted, and no report.
  A report carries only its case and, for an alignment fallback, two lengths, never text, a block ID or a Yjs item ID.

## Decisions

- `src/` imports the fork as `proof-sdk-upstream/src/…`, from the committed tarball `proof-sdk-<commit>.tgz`, whose `exports` give Bun and Vite the sources and tsc generated declarations, since the sources do not type-check.
  An import the tarball does not export yet means repacking it (`docs/upstream.md`).

- A fix to the editor's or a parser's dependency is a patch in the root `patchedDependencies`, named in `docs/upstream.md` with the rows that fail without it.

- No path deletes an unsent edit the page cannot send: a row that no longer fits the document is marked parked, a row of a removed document and a row below the document's count of deletes are kept as they are, and only the person's Discard, an acknowledgement or an applied restore deletes a row (`src/pending-edits.ts`).
  Rows are keyed by the document's id behind `"\u0001"`, out of the reach of an older build's tab, which deletes rows in `[id] .. [id, []]`; this build reads both forms.
  A row records the count of the document's deletes and the signed-in login, and a row of another login is neither restored nor counted.
  A store keeps the count it reports after every stored and acknowledged row in memory (`src/pending-count.ts`), from one read of the document's rows, and changes it with its own records and clears, so a keystroke reads no row.
  It reads the rows again where it cannot follow a change: its drop or park, a write it refused, an admission, and a write another store makes, which makes this tab's other stores of the document let go of their counts as it is asked for, and tells them, and other tabs on the `dispatch-pending-edits` broadcast channel, once every write then in flight for the document has settled (`src/pending-notices.ts`).
  A tab of an earlier build (v36.7.0, v37.0.0) tells no tab of its writes: while the last read held a row of its form, every tally reads the rows again, and a row such a tab adds to a document that held none is counted from the next admission.

## Build and deploy

There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite bundles into the web app.
The package is private; `docs/upstream.md` says how to move the fork pin.

## Where to start

- `src/lib.ts`: the editor and its handle.

- `docs/copied-files.md`: which files are copies.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package and what it serves:

- `.dispatch/architecture/proof-editor.md`: the document editor.

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Go document schema.
