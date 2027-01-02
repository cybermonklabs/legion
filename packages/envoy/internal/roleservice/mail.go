package roleservice

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const endLead = time.Hour

func newMail(stores Stores, options Options) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: stores.Mail, Now: options.Now, MaxAge: rolelease.CopyAge, Skew: ClockLimit, Lead: endLead,
		PageBytes: stores.MaxAnswer - native.RolePageMetadataMaxBytes, Fits: pageBytes, Ended: options.Signals.endedBy,
		Note: func(c rolemailbox.Copy) (string, error) {
			record, err := copyRecord(c)
			if err != nil {
				options.Logger.Error("a copy cannot be read", "error", err)
				return "", err
			}
			note, err := json.Marshal(record.Mentions)
			return string(note), err
		},
	}
}

func copyRecord(c rolemailbox.Copy) (rolelease.CopyRecord, error) {
	record, ours, err := rolerecord.OfMeta(c.Meta)
	if !ours {
		return rolelease.CopyRecord{}, fmt.Errorf("%w: message %s has no record", rolemailbox.ErrForeign, c.ID)
	}
	if err != nil {
		return rolelease.CopyRecord{}, fmt.Errorf("%w: copy %s: %w", rolemailbox.ErrUnreadable, c.ID, err)
	}
	return record, nil
}

// CopyOf is the copy that Send stores for ask, but for the random ids of its notice. A listener measures with it
// (rolestore.SendBytes) a message that it takes itself, before the role's group is on this side.
func CopyOf(by rolelease.Caller, ask SendRequest, public rolelease.Public) (rolemailbox.Copy, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return rolemailbox.Copy{}, fmt.Errorf("%w: %w", ErrInvalidSend, err)
	}
	m, err := newMessage(by, role, public, ask, time.Now())
	if err != nil {
		return rolemailbox.Copy{}, err
	}
	meta, err := rolerecord.Meta(m.record)
	return rolemailbox.Copy{Ref: rolemailbox.Ref{ID: rolemailbox.ID(m.id)}, Meta: meta, Body: m.body}, err
}

// PageBytes is what an answer takes that hands out c alone.
func PageBytes(c rolemailbox.Copy) int { return native.RolePageMetadataMaxBytes + pageBytes(c) }

func pageBytes(c rolemailbox.Copy) int {
	record, _ := copyRecord(c)
	project := ""
	for _, named := range record.Projects {
		if len(named) > len(project) {
			project = named
		}
	}
	return 1 + native.RolePageCopyBytes(native.RoleMailCopy{
		Copy: string(c.ID), PublicationDigest: record.Digest, OriginSubject: record.Origin, OriginProject: project, Body: string(c.Body),
	})
}
