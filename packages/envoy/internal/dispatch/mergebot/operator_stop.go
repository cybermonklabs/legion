package mergebot

import "time"

// OperatorStop is a stop of a repository's landings that an operator set, with PUT
// /api/internal/merge-bot/stops/{owner}/{repo}. While it stands, the bot sends no merge call and
// posts no merge-bot success in the repository. It reads the stop again before each of them, so a
// stop that is set while a landing is under way stops that landing before its next merge call. The
// bot still settles the merges that it sent, takes back each success that no merge holds, and keeps
// its stagings; a passed staging waits in flight and lands once the stop is cleared. By names the
// operator and Reason says why, in the operator's words.
type OperatorStop struct {
	Repo      string
	By        string
	Reason    string
	StoppedAt time.Time
}
