package roleservice

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	copyHeader                 = "Envoy-Role-Copy"
	authenticatedSessionHeader = "Envoy-Role-Authenticated-Session"
	endLead                    = time.Hour
)

type waitingRolePublication struct {
	rolelease.Mentions
	Session string `json:"session,omitempty"`
}

func (n waitingRolePublication) proof(id string, at time.Time) *listenerwire.KeptRolePublication {
	if n.Session == "" || at.IsZero() {
		return nil
	}
	return &listenerwire.KeptRolePublication{ID: id, Session: n.Session, At: at.UnixMilli(), Until: at.Add(rolelease.CopyAge).UnixMilli()}
}

func newMail(stores Stores, options Options) *rolemailbox.Box {
	return &rolemailbox.Box{
		Store: stores.Mail, Barrier: native.RoleMailboxPrefix + "hold.barrier", Now: options.Now, MaxAge: rolelease.CopyAge, Skew: ClockLimit,
		Lead: endLead, PageBytes: stores.MaxAnswer - native.RolePageMetadataMaxBytes, Fits: pageBytes, Ended: options.Signals.endedBy,
		Note: func(c rolemailbox.Copy) (string, error) {
			record, err := copyRecord(c)
			if err != nil {
				options.Logger.Error("a copy cannot be read", "error", err)
				return "", err
			}
			waiting := waitingOfCopy(c, record)
			note, err := json.Marshal(waiting)
			return string(note), err
		},
	}
}

func waitingOfCopy(c rolemailbox.Copy, record rolelease.CopyRecord) waitingRolePublication {
	waiting := waitingRolePublication{Mentions: record.Mentions}
	if session := c.Meta[authenticatedSessionHeader]; session != "" && record.From.Kind == rolelease.CallerSession && session == record.From.Session {
		waiting.Session = session
	}
	return waiting
}

func copyMeta(m message) (map[string]string, error) {
	text, err := rolelease.EncodeCopy(m.record)
	meta := map[string]string{copyHeader: base64.StdEncoding.EncodeToString(text)}
	if m.authenticatedSession != "" {
		meta[authenticatedSessionHeader] = m.authenticatedSession
	}
	return meta, err
}

func copyRecord(c rolemailbox.Copy) (rolelease.CopyRecord, error) {
	header, ours := c.Meta[copyHeader]
	if !ours {
		return rolelease.CopyRecord{}, fmt.Errorf("%w: message %s has no record", rolemailbox.ErrForeign, c.ID)
	}
	text, err := base64.StdEncoding.DecodeString(header)
	var record rolelease.CopyRecord
	if err == nil {
		record, err = rolelease.DecodeCopy(text)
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
	meta, err := copyMeta(m)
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
