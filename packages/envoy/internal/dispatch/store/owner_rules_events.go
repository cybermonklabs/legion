package store

// OwnerReadsAskOpenings finds which event opened an ask that an event of the reader's page tells of.
// The reader may see that event and not the opening one, and gets only the opening event's id.
const OwnerReadsAskOpenings OwnerRule = "find the event that opened an ask of the reader's page"

// OwnerReadsPostMarks reads whether the posts that the events of a reader's page carry were edited or
// deleted. A deleted post's event loses its body even when the post's own row is hidden.
const OwnerReadsPostMarks OwnerRule = "read the edit and deletion marks of posts in the reader's page"

// OwnerCountsAskMentions counts what refers to an ask that an event of the reader's page tells of, and answers
// the number alone. An ask has one stored count for every reader, so a route and a live view give the same one.
const OwnerCountsAskMentions OwnerRule = "count what refers to an ask of the reader's page"

// OwnerReadsOwnLog reads the event log of an issue or a document whose row the request's own role has just read: a page of its
// events, how many there are, where it ends, and which documents the page's posts belong to. The log keeps the place of each event, so
// the handler takes out of an event what its reader may not see, and no row policy leaves an event out.
const OwnerReadsOwnLog OwnerRule = "read the log of an issue or a document that the caller reads"
