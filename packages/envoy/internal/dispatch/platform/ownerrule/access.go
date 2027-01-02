package ownerrule

// RecordsReachedProjects records which sessions reached a project when a person loses it. The rules for sessions read
// that record, and no request may write it. The caller gets nothing of it back.
const RecordsReachedProjects Rule = "record the projects that the sessions of a person who loses one reached"
