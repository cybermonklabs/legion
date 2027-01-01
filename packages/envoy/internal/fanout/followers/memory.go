package followers

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Memory is what this process holds of its slices, which the answering connection's goroutine reads.
//
// Slices are the slices that it owns and whose lists stand at a place of the log. Owned says whether it
// still owns one: Server asks once more when the answer is ready to go. Read reads one slice at one
// place, and can be asked for a slice that was lost since Slices named it: Server sends nothing of what
// it gives then. PrivateList is the newest read of the list of private projects on the present storing
// connection.
//
// Nothing here waits for a store. Read holds the slice's lock for its lookups alone and hands out
// references to what no later message changes, so that a question delays no message of the log.
type Memory interface {
	Slices() []int
	Owned(slice int) bool
	Read(slice int, topic string) Reading
	PrivateList() PrivateList
}

// Reading is one slice at message LogSeq of the log LogID. Followers are the slice's own sessions whose
// list in force follows the topic, by route's rule for copies. Unresolved says that the slice holds a
// session whose list it cannot read or has yet to find in the log, which could be a follower.
type Reading struct {
	LogID      string
	LogSeq     uint64
	Followers  []Follower
	Unresolved bool
}

// Follower is a session, the topics of its list in force that match the asked one, as route.Followers gives
// them, and the projects of that list.
type Follower struct {
	Session  string
	Topics   []string
	Projects []string
}

// PrivateList is one read of Dispatch's list of private projects at its stream's leader. Readable says
// that the whole read answered and decoded, Synced that Dispatch's mark of a whole list stood in it.
// ReadStart is the moment before the read began. Nobody changes Projects, the private ones, afterwards.
type PrivateList struct {
	Readable  bool
	Synced    bool
	ReadStart Instant
	Projects  map[string]bool
}

// Instant is one moment on two clocks: the wall clock, which can be set back, and a monotonic one, which
// can stand while the machine sleeps.
type Instant struct {
	Wall      time.Time
	Monotonic time.Duration
}

// Now is this moment on the process's own clocks.
func Now() Instant {
	now := time.Now()
	return Instant{Wall: now, Monotonic: now.Sub(started)}
}

var started = time.Now()

const privateListLife = time.Minute

// Doubt says why the read does not count as whole at now: one of the FanoutIncompletePrivateList causes, or
// nothing where it does.
func (p PrivateList) Doubt(now Instant) string {
	age := max(now.Monotonic-p.ReadStart.Monotonic, now.Wall.Round(0).Sub(p.ReadStart.Wall))
	switch {
	case !p.Readable:
		return native.FanoutIncompletePrivateListUnreadable
	case !p.Synced:
		return native.FanoutIncompletePrivateListUnsynced
	case age > privateListLife:
		return native.FanoutIncompletePrivateListStale
	}
	return ""
}
