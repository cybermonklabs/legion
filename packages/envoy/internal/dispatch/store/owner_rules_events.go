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
