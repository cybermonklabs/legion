// Package architecture is the importer of the architecture notes of a project. For each source of
// the project, the importer reads the notes (.dispatch/architecture/*.md) from the repository of
// the source on GitHub. It lists the directory, takes each note whose Git blob id is that of the
// note of the same name in the source's stored snapshot from there, and reads only the others. It
// checks the note set as a whole (notes.Parse), and an invalid note set
// gives one error that names each problem. It refuses an invalid note set whole, and the previous
// model of the source stays in place. It stores a valid note set as a snapshot of its commit,
// which no later import changes, and in the component tables. A failure of GitHub or of the notes is
// recorded on the source's row; a failure of the database is returned with nothing recorded, so the
// next sync imports the source. While a source's architecture tree
// keeps its SHA, the importer reads notes that do not parse, or are over a size limit, once: the
// source's row records the tree with the failure, and a later sync of that tree by any process of
// the same build records the failure again without reading the notes. A failure that another
// build, or a later write of the source's sync, recorded does not count.
//
// A read of GitHub starts only from a read the source's row says is owed (read_owed_at), or from a
// grant on a source whose access GitHub refused (below). An event that says the source may have
// changed marks it owed in the transaction that records the event: a push of its branch
// (Importer.Pushed, in the delivery intake's transaction that claims the push's delivery, so a
// delivery that comes back marks nothing and asks GitHub nothing, and its read starts only once that
// transaction commits), which also ends a backoff so the source is due at once; a save in Settings of
// a source turned on, whose read waits until 5 minutes after the first save no read has served yet
// (a save of a source owed nothing, a save during a read, which it fences, and the save that adds a
// source each hold the read 5 minutes; a later save keeps the earlier time), so saves within those 5
// minutes share one read, while a save leaves a read already due at once due at once and shortens a
// backoff to at most 5 minutes; and a person's sync (the Refresh button or `dispatch
// architecture-sync`), which reads at once. A grant (Importer.MarkGranted: the App
// installed or unsuspended, repositories added to an installation, or new permissions accepted)
// leaves a separate mark for the next read already due. A source whose last answer refused the
// App's access is due on that mark alone once the answer is 5 minutes old, so a grant that restores
// the access is read within minutes; a source whose access stays refused is read on such a grant,
// 5 minutes or more after its last answer, on an event that marks it, or on the daily mark below.
// Adding repositories to an installation marks only the repositories the event names. A person's
// sync in a process that runs a read of the source waits for that read, and answers with it when
// that read looked the branch head up after the call. Else the person's sync writes its mark, and
// claims the read in the same statement unless a read holds the source and may still ask GitHub:
// it never takes the source from such a read, so it cuts none of that read's requests. It waits
// for an answer stored for a mark at or after its own, read in the same statement that finds it,
// and claims the read itself once the read that holds the source may ask GitHub nothing more (2
// minutes after that read's claim) and no stored answer covers its mark; a read still storing then
// loses its claim and stores nothing, and the person's own read stores the answer. A save in
// Settings sets answered_marks to 0, so only an answer for the settings in force covers a mark. A
// person's sync reads a source turned off in Settings too; no other mark reaches one, and no claim
// takes one. Each process marks, as it starts and each hour, each source no answer of GitHub
// reached for a day, and each source the release before marked by clearing succeeded_at (Run). It
// asks GitHub nothing to do so. While the push intake's hold is live (PushIntakeHold), it leaves
// out a source whose last read refused its notes at the tree it read, as the release before then
// reads such a source only on an event; with no live hold no push reaches the importer, and it
// marks such a source a day after its last answer, where the release before reads it at each pass.
//
// Each process claims owed sources, oldest mark first, with up to four reads at once: after a mark
// it wrote commits, and each minute. A claim holds the source for 5 minutes in the database's time.
// Before a read asks GitHub anything it checks that its claim is still its own, that no save in
// Settings came after the claim, and that the claim has 3 minutes or more left. Its requests end when
// 3 minutes are left and its writes when the claim ends, both counted from a reading of the clock
// before that check. Every store of the read fences on the claim, on the claim's end by the
// database's clock and on the count of saves in Settings the claim read. So a read whose claim
// another read took (after a stopped process, or once its read time passed), whose claim ended, or
// whose settings a save replaced, stores nothing: no answer, no failure and no retry time. A save
// leaves a live claim in place, so no read starts beside it. Marks of several sources lock their
// rows in the order a store locks a project's rows. A read GitHub answered (the notes stored, the
// notes refused for what they hold, or the App's access refused) clears the owed read, unless an
// event marked the source again after the read counted its marks, just before it asked GitHub for
// the branch head, and stamps answered_at and answered_marks. A read GitHub did not answer
// anywhere (a 5xx, a rate limit, a network failure, the deadline) records the failure and keeps the
// source owed until read_retry_at, 15 minutes after the first such read, then 30 minutes, then each
// hour, whatever marked the source during the read: a push after the read's head lookup waits for
// that retry, which then starts from the head lookup, with no request more; a person's sync
// (Refresh) reads at once. It also keeps the listings and blobs it got and the part it failed on
// (read_parts, readParts), since a tree and a blob never change: the next read, in any process and
// of any build, asks GitHub for none of them again. It keeps the .dispatch listing of one commit,
// one notes listing, which a read at another commit takes where the .dispatch listing names the
// same tree, and only the blobs those listings name: at most one notes set and one CI checks map.
// The listing of a directory of more than 1,000 entries keeps the entries the rule keptRule names
// takes, which a read of every build reads. When no push, save, grant or person's sync marked the
// source and no other writer read it since, one retry of the streak asks first for the part that
// failed and looks the head up only once that part answers (probe); each later retry of the streak,
// and any read after a new mark, starts from the head lookup, so a part GitHub keeps refusing hides
// no moved head. A failed lookup of the default branch for the CI checks map fails no read: the
// read goes on without the authority to change the map (mapAuthority). A read that a failure of the
// database stopped records no failed read and no retry time, and does not give its claim back; it
// stores only the parts it got, under its claim (keepReadParts), so the next read asks GitHub for
// none of them again and makes no probe the read made. The source stays owed, and the first claim
// after the claim's 5 minutes reads it, with no person's sync. A give-back would let the same reader
// claim the source again at once. A person's sync in the process of that read, which knows the read
// ended, takes its claim at once. So one read of a source runs at a time; a lost event leaves a
// source stale for 24 hours after its last answer, plus the hour to the next mark, the minute to
// the next claim and the read's 2 minutes, once GitHub answers, and, while the push intake's hold
// is live, a source whose notes the last read refused until its next event; and a quiet source
// costs one read a day. A person's sync in another process waits until 2 minutes after the kept
// claim, within its own 2-minute call. A read a person's sync claims, at once or after a wait, runs
// to its own read time, not to the end of the call: the end of the call cuts no request of the
// read, and the person may get the call's timeout while the read stores the answer.
package architecture
