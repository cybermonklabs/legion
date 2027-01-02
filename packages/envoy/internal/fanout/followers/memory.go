package followers

import "github.com/cybermonklabs/legion/packages/envoy/internal/visible"

// Memory is what this process holds of its slices, which the answering connection's goroutine reads.
//
// Slices are the slices that it owns and whose lists stand at a place of the log. Owned says whether it
// still owns one: Server asks once more when the answer is ready to go. Read reads one slice at one
// place, and can be asked for a slice that was lost since Slices named it: Server sends nothing of what
// it gives then. PrivateList is the list of private projects that counts now on the present storing
// connection.
//
// Nothing here waits for a store. Read holds the slice's lock for its lookups alone and hands out
// references to what no later message changes, so that a question delays no message of the log.
type Memory interface {
	Slices() []int
	Owned(slice int) bool
	Read(slice int, topic string) Reading
	PrivateList() visible.PrivateList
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
