// Package rolerecord reads from the text of a role message what its record and the notice of its end say. The role
// service asks it for a send, and the mover for a message that a listener holds.
package rolerecord

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	daemonNotices = "notifications.envoy.kept.daemon."
	publishedKey  = "publish."
	metaKey       = "Envoy-Role-Record"
)

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// DaemonLane is where the daemon of project hears how its message to role ended.
func DaemonLane(project string, role rolelease.Role) string {
	return daemonNotices + strings.ToUpper(project) + "." + role.Key()
}

// Mentions are the projects that the message text, first stored under origin, names.
func Mentions(origin string, text []byte) rolelease.Mentions {
	read := frameprojects.Read(text)
	named, err := read.Projects()
	for _, project := range read.UndeliveredProjects(frameprojects.Reader{}) {
		if !projectKey.MatchString(project) {
			err = frameprojects.ErrDispatchProjectUnread
			continue
		}
		named = append(named, project)
	}
	return rolelease.Mentions{Projects: append(named, contracts.SubjectProjects(origin)...), Placed: err == nil, Login: read.Login}
}

// Text reads a message as the role service stores it.
func Text(body []byte) (item contracts.Envelope, err error) {
	text := native.StatedEnvelope(body)
	if text == nil {
		text = body
	}
	return item, json.Unmarshal(text, &item)
}

// Meta is what a stream of role mail keeps of record beside the text of its message.
func Meta(record rolelease.CopyRecord) (map[string]string, error) {
	text, err := rolelease.EncodeCopy(record)
	return map[string]string{metaKey: base64.StdEncoding.EncodeToString(text)}, err
}

// OfMeta reads what Meta wrote. It is false for a message that neither the role service nor a mover stored.
func OfMeta(meta map[string]string) (record rolelease.CopyRecord, ours bool, err error) {
	header, ours := meta[metaKey]
	if !ours {
		return rolelease.CopyRecord{}, false, nil
	}
	text, err := base64.StdEncoding.DecodeString(header)
	if err == nil {
		record, err = rolelease.DecodeCopy(text)
	}
	return record, true, err
}

// Ended is a message of the role service whose end its sender is told of.
type Ended struct {
	Role     rolelease.Role
	Body     []byte
	Record   rolelease.CopyRecord
	Sequence uint64
	First    time.Time
	At       time.Time
}

type dispatchNotice struct {
	EventID       string `json:"event_id"`
	SourceEventID string `json:"source_event_id"`
	Role          string `json:"role"`
	Attempt       int    `json:"attempt"`
	DedupeKey     string `json:"dedupe_key"`
	Sequence      uint64 `json:"sequence"`
	KeptAt        int64  `json:"kept_at"`
	DroppedAt     int64  `json:"dropped_at"`
	FinalReason   string `json:"final_reason"`
}

// Notice is the body of n, in the form that its reader takes.
func Notice(e Ended, n rolelease.Notice) ([]byte, error) {
	item, err := Text(e.Body)
	if err != nil {
		return nil, fmt.Errorf("the text of the message: %w", err)
	}
	switch n.Reader {
	case rolelease.CallerDispatch:
		return json.Marshal(dispatchNotice{
			EventID: item.EventID, SourceEventID: item.SourceEventID, Role: e.Role.Key(), Attempt: 1, DedupeKey: item.DedupeKey,
			Sequence: e.Sequence, KeptAt: e.First.UnixMilli(), DroppedAt: e.At.UnixMilli(), FinalReason: n.Reason,
		})
	case rolelease.CallerDaemon:
		return json.Marshal(listenerwire.RoleLaneException{
			OriginalTopic: item.Topic, EventID: item.EventID, Reason: n.Reason, PayloadSummary: item.PayloadSummary, Payload: item.Payload,
			DedupeKey: item.DedupeKey, Source: item.Source, SourceSession: item.SourceSession,
		})
	}
	item.SourceSession = e.Record.From.Session
	reason := rolenotice.Expired
	if n.Reason == rolelease.EndRefused {
		reason = rolenotice.RecipientRefused
	}
	return json.Marshal(rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: e.Role.Key(), Copy: item, Key: strings.TrimPrefix(item.DedupeKey, publishedKey), KeptAt: e.First, DroppedAt: e.At,
		Drop: rolenotice.Drop{Reason: reason},
	}, n.EventID, n.ID))
}
