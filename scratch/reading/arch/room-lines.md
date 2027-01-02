- An open document has one text, which whoever needs it first makes (`internal/dispatch/docs/roomtext`).
  A commit makes none, with either copy of the code: it checks the blocks that it touched and notes a digest of each.
  A reader, an edit, a settlement or a close compares those digests with the ones of the newest finished text and has the codec write only what differs, outside the document's lock.
  A call to the codec takes longer than a commit may hold the lock, and a text that nobody reads costs nothing.
  A finished text keeps its place by the change that it shows, so a commit during the call does not throw it away.
  The readers that wait for one text share one call, which runs under the service's own context: a reader who leaves does not end it for the others.

- A document that opens takes the text of its newest version and reads it once, when somebody first wants it.
  Its blocks keep their bytes until they change, whoever wrote them, so opening, closing and settling an unchanged document writes nothing.
  A block whose saved bytes read otherwise than the live document also keeps them until it changes, as long as nothing changed the document after that version.
  The server's Go code does this only for a version that the editor's code wrote: it writes the text of any other version again at the load, because it serves an older build's spelling as its own.

- Where the codec gives no answer, a document stays open and its edits stay stored, and what needs its text answers that the service is not available.
  A settlement then stops before it writes into the document, and that counts as no failure, since failures close the document.
  After a limit it waits the longest interval, because a busy machine can be the cause.
  A rebuild gives the error back: a refused text lets it fall back to the newest version, and a missing answer would then delete the edits after that version.
