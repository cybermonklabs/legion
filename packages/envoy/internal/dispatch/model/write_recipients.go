package model

import (
	"github.com/sjawhar/envoy/dispatchwire/recipients"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type WriteRecipients = recipients.WriteRecipients

type WriteRecipient = recipients.WriteRecipient

type WriteRecipientAttempt = recipients.WriteRecipientAttempt

type WriteEventDestinations struct {
	Event    Event
	Subjects []string
	Items    []WriteRecipient
	// Login is the event's access.ProtectedProjects.LoginEntry.
	Login native.LoginEntry
	// MissedProject is the event's project while some person may not see it (access.SomebodyMissesSQL), and
	// empty while everybody does.
	MissedProject string
}
