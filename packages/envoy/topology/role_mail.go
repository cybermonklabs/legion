package topology

import (
	"crypto/sha256"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RoleMailStream is the number of one stream of role mail. The mail of a role lies in one of them alone.
type RoleMailStream int

// RoleMailStreams is how many there are, on every hub.
const RoleMailStreams RoleMailStream = 4

// The metadata in which each stream of role mail says which one it is, and of how many.
const (
	RoleMailNumberMetadataKey = "envoy_role_mail_number"
	RoleMailCountMetadataKey  = "envoy_role_mail_count"
)

// RoleMailStreamOf is the stream of a role. Whoever stores, moves or reads role mail has to ask it: with
// another result the mail that waits is not found.
func RoleMailStreamOf(project, role string) RoleMailStream {
	sum := sha256.Sum256([]byte(project + "." + role))
	return RoleMailStream(sum[0]) % RoleMailStreams
}

// Name is the name of the stream.
func (n RoleMailStream) Name() string { return "ENVOY_ROLE_MAILBOXES_" + strconv.Itoa(int(n)) }

// Prefix is what the subject of each message in the stream begins with. A copy is on
// <Prefix><project>.<role>.<copy id>.
func (n RoleMailStream) Prefix() string {
	return native.RoleMailboxPrefix + strconv.Itoa(int(n)) + "."
}

func holdsRoleMail(stream string) bool {
	for n := range RoleMailStreams {
		if n.Name() == stream {
			return true
		}
	}
	return false
}

// HoldBarrier is the subject of the message with which the held operator marks in the stream where a hold
// began. It is no copy: it has two words after the prefix.
func (n RoleMailStream) HoldBarrier() string { return n.Prefix() + "hold.barrier" }

// Metadata is what the stream says of itself.
func (n RoleMailStream) Metadata() map[string]string {
	return map[string]string{
		RoleMailNumberMetadataKey: strconv.Itoa(int(n)),
		RoleMailCountMetadataKey:  strconv.Itoa(int(RoleMailStreams)),
	}
}
