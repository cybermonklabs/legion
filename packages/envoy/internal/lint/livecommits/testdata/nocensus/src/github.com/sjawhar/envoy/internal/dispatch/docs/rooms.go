// Package docs has lost the rows of its classification test.
package docs // want `^livecommits: no test file of package docs declares liveCommitRows, so no call that can commit into a document is held to a row of TestEveryCommitIntoALiveRoomIsClassifiedOnce$`

// rewriteLive rewrites the room.
func rewriteLive() {}

// repair commits into the room.
func repair() {
	rewriteLive() // allowed: no rows, so the rule reads no commit
}
