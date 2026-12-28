package rolesend

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SendBegan is what Dispatch knows of when a send began, as the comment about it says it.
type SendBegan string

const (
	// NeverTried is a post that ended before its first try.
	NeverTried SendBegan = "It was never tried"
	// FirstTryUnknown is a post that an older build tried without a record of when.
	FirstTryUnknown SendBegan = "The time of its first try is not known"
)

// FirstTriedAt is a post whose first try left at.
func FirstTriedAt(at time.Time) SendBegan {
	return SendBegan("It was first tried at " + model.CommentTime(at))
}

// FirstKeptAt is an event whose first copy was kept for the role at.
func FirstKeptAt(at time.Time) SendBegan {
	return SendBegan("It was first kept at " + model.CommentTime(at))
}

// WrittenAt is an event that ended without a keep. Dispatch does not know when it first tried one.
func WrittenAt(at time.Time) SendBegan {
	return SendBegan("It was written at " + model.CommentTime(at))
}

// MayHaveArrivedAdvice is what a comment advises about a send that may have arrived.
const MayHaveArrivedAdvice = "An agent that held this role may have received it and acted on it. " +
	"Check whether the work is done before you ask for it again."

// UndeliveredSend is a send to a role that ended with no session known to have taken it, as the
// comment that Dispatch writes about it tells it. What names what was sent, in Markdown: an event by
// its type and what it is about, a post by its reference. Stopped is when Dispatch stopped. Reason is
// why, in Markdown, as a clause with no full stop.
type UndeliveredSend struct {
	What    string
	Role    string
	Arrival Arrival
	Began   SendBegan
	Stopped time.Time
	Reason  string
}

// Comment is the body of the comment about s.
func (s UndeliveredSend) Comment() string {
	outcome := fmt.Sprintf("Dispatch did not deliver %s to the role `%s`", s.What, s.Role)
	advice := "To deliver it, find the session that should hold this role, and send it the work again."
	switch s.Arrival {
	case MayHaveArrived:
		outcome = fmt.Sprintf("Dispatch does not know whether %s reached the role `%s`", s.What, s.Role)
	case NoReadRecorded:
		outcome = fmt.Sprintf("No read of %s by the role `%s` was recorded", s.What, s.Role)
	}
	if s.Arrival != NotDelivered {
		advice = MayHaveArrivedAdvice
	}
	return fmt.Sprintf("%s. %s, and Dispatch stopped at %s: %s. %s", outcome, s.Began, model.CommentTime(s.Stopped), s.Reason, advice)
}
