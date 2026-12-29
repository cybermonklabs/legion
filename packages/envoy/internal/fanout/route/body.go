package route

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var measure = copyrules.FinishedBody

const maxFinishedBody = copyrules.MaxFinishedBody

func publisherOf(subject string) string {
	switch {
	case native.PublisherSourceAllowed(native.CopyPublisherDispatch, subject):
		return native.CopyPublisherDispatch
	case native.PublisherSourceAllowed(native.CopyPublisherGithub, subject):
		return native.CopyPublisherGithub
	case copyrules.OnEnvoyLane(subject):
		return native.CopyPublisherEnvoy
	case native.ParseAgentInputSubject(subject).Class != native.AgentInputOutside:
		return native.CopyPublisherLegionDaemon
	}
	return native.CopyPublisherAgent
}

type mail struct {
	Message
	read     bool
	envelope contracts.Envelope
	err      error
	common   native.CopyBody
	whole    *built
	gapped   bool
}

type built struct {
	kind string
	body []byte
	err  error
}

func (msg *mail) load() error {
	if msg.read {
		return msg.err
	}
	msg.read = true
	msg.envelope, msg.err = listenerwire.DecodeEnvelope(msg.Data)
	if msg.err != nil {
		return msg.err
	}
	var msgID string
	if ids := msg.Header[copyrules.HeaderMsgID]; len(ids) > 0 {
		msgID = ids[0]
	}
	publication, _ := native.SourcePublicationID(msgID, msg.LogID, msg.Seq)
	digest, err := native.ComputePublicationDigest(native.StatedSender(msg.Data), publication, msg.Subject)
	if err != nil {
		msg.err = err
		return err
	}
	project, _, _ := contracts.SubjectProject(msg.Subject)
	if project == contracts.NoProject {
		project = ""
	}
	msg.common = native.CopyBody{
		FirstAt:           uint64(msg.StoredAt / 1e6),
		PublicationDigest: digest.String(),
		Publisher:         publisherOf(msg.Subject),
		MentionDedupeKeys: msg.envelope.MentionDedupeKeys,
		OriginSubject:     msg.Subject,
		OriginProject:     project,
	}
	return nil
}

func (msg *mail) copyFor(id string, judge *ListEntry, text []byte) (c Copy, ok bool, err error) {
	if msg.load() != nil {
		return Copy{}, false, nil
	}
	if !native.ValidCopyMessageID(msg.envelope.EventID) {
		msg.gapped = true
		c, err := gapCopy(id, judge, native.FanoutGapMessageIDTooLong, msg.Seq, msg.StoredAt)
		return c, err == nil, err
	}
	var b built
	if text == nil {
		if msg.whole == nil {
			item := msg.envelope
			item.GithubBody = ""
			whole := msg.build(withoutGithubBody(msg.Data), item)
			msg.whole = &whole
		}
		b = *msg.whole
	} else {
		text = withoutGithubBody(text)
		item, err := listenerwire.DecodeEnvelope(text)
		if err != nil {
			return Copy{}, false, nil
		}
		b = msg.build(text, item)
	}
	if b.err != nil {
		return Copy{}, false, nil
	}
	return Copy{
		Session:   id,
		Context:   judge.Rights.Context(),
		Kind:      b.kind,
		ListSeq:   firstSeq(judge),
		Change:    judge.Change,
		MessageID: msg.envelope.EventID,
		Body:      b.body,
	}, true, nil
}

func (msg *mail) build(text []byte, item contracts.Envelope) built {
	size, tooLarge, err := measure(item)
	if err != nil {
		return built{err: err}
	}
	if !tooLarge {
		if body, err := msg.encode(string(text)); err == nil {
			return built{kind: KindMessage, body: body}
		}
	}
	body, err := msg.word(size)
	return built{kind: KindTooLarge, body: body, err: err}
}

func (msg *mail) encode(text string) ([]byte, error) {
	body := msg.common
	body.Body = text
	encoded, err := body.Encode()
	if err != nil && len(body.MentionDedupeKeys) > 0 {
		body.MentionDedupeKeys = map[string]string{}
		encoded, err = body.Encode()
	}
	return encoded, err
}

func withoutGithubBody(text []byte) []byte {
	if !bytes.Contains(text, []byte(`"github_body"`)) {
		return text
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(text, &fields) != nil {
		return text
	}
	if _, held := fields["github_body"]; !held {
		return text
	}
	delete(fields, "github_body")
	kept, err := contracts.EncodeInStoredOrder(text, fields)
	if err != nil {
		return text
	}
	return kept
}

const tooLargeReason = "too_large"

const (
	ownerRunes    = 39
	repoNameRunes = 100
)

type tooLargePayload struct {
	Reason         string   `json:"reason"`
	EventID        string   `json:"event_id,omitempty"`
	OriginalTopic  string   `json:"original_topic"`
	StreamSeq      uint64   `json:"stream_seq"`
	Size           int      `json:"size"`
	FrameSize      int64    `json:"frame_size"`
	MaxPayload     int64    `json:"max_payload"`
	Source         string   `json:"source,omitempty"`
	SourceSession  string   `json:"source_session,omitempty"`
	PayloadSummary string   `json:"payload_summary,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Cut            []string `json:"cut,omitempty"`
}

type wordTexts struct {
	eventID, topic, source, sourceSession, summary, repo, role, traceID string
	holderEpoch                                                         *int64
}

func (msg *mail) word(frameSize int64) ([]byte, error) {
	held := msg.heldTexts()
	var err error
	for _, carried := range []wordTexts{held.carried(msg.Subject), {topic: msg.Subject}} {
		var text []byte
		if text, err = msg.notice(held, carried, frameSize); err != nil {
			return nil, err
		}
		var body []byte
		if body, err = msg.encode(string(text)); err == nil {
			return body, nil
		}
	}
	return nil, err
}

func (msg *mail) heldTexts() wordTexts {
	e := msg.envelope
	held := wordTexts{
		eventID: e.EventID, topic: e.Topic, source: e.Source, sourceSession: e.SourceSession,
		holderEpoch: e.HolderEpoch, role: e.Role, traceID: e.TraceID,
	}
	if !msg.namesAnotherProject() {
		held.summary = e.PayloadSummary
	}
	if _, repo, named := contracts.SubjectProject(msg.Subject); named {
		held.repo = repo
	}
	return held
}

func (msg *mail) namesAnotherProject() bool {
	named, err := frameprojects.Read(msg.Data).Projects()
	if err != nil {
		return true
	}
	for _, project := range append(named, contracts.SubjectProjects(msg.Subject)...) {
		if project != msg.common.OriginProject {
			return true
		}
	}
	return false
}

func (held wordTexts) carried(subject string) wordTexts {
	topic := held.topic
	if strings.TrimSpace(topic) == "" || len(topic) > contracts.SubjectMaxBytes {
		topic = subject
	}
	role := wordField(held.role)
	if role != held.role {
		role = ""
	}
	var epoch *int64
	if held.holderEpoch != nil && *held.holderEpoch >= 1 {
		epoch = held.holderEpoch
	}
	return wordTexts{
		eventID: wordField(held.eventID), topic: topic, source: wordField(held.source),
		sourceSession: wordField(held.sourceSession), summary: wordField(held.summary),
		repo: wordRepo(held.repo), holderEpoch: epoch, role: role, traceID: wordField(held.traceID),
	}
}

func (held wordTexts) cut(carried wordTexts) []string {
	var cut []string
	for _, text := range []struct{ name, held, carried string }{
		{"event_id", held.eventID, carried.eventID},
		{"original_topic", held.topic, carried.topic},
		{"source", held.source, carried.source},
		{"source_session", held.sourceSession, carried.sourceSession},
		{"payload_summary", held.summary, carried.summary},
		{"repo", held.repo, carried.repo},
		{"holder_epoch", epochText(held.holderEpoch), epochText(carried.holderEpoch)},
		{"role", held.role, carried.role},
		{"trace_id", held.traceID, carried.traceID},
	} {
		if text.held != "" && text.carried != text.held {
			cut = append(cut, text.name)
		}
	}
	return cut
}

func (msg *mail) notice(held, carried wordTexts, frameSize int64) ([]byte, error) {
	seq := strconv.FormatUint(msg.Seq, 10)
	noticeID := id.Keyed(tooLargeReason + "\x00" + msg.LogID + "\x00" + seq)
	payload := tooLargePayload{
		Reason: tooLargeReason, EventID: carried.eventID, OriginalTopic: carried.topic, StreamSeq: msg.Seq,
		Size: len(msg.Data), FrameSize: frameSize, MaxPayload: maxFinishedBody, Source: carried.source,
		SourceSession: carried.sourceSession, PayloadSummary: carried.summary, Repo: carried.repo, Cut: held.cut(carried),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	named := cmp.Or(payload.EventID, "the message at stream sequence "+seq)
	notice := contracts.Envelope{
		EventID:        noticeID,
		Source:         "envoy",
		SourceEventID:  cmp.Or(payload.EventID, noticeID),
		Topic:          payload.OriginalTopic,
		DedupeKey:      "envoy." + tooLargeReason + "." + noticeID,
		IssuedAt:       msg.StoredAt / 1e6,
		PayloadSummary: fmt.Sprintf("a message too large to deliver: %s on %s, %d bytes", named, wordField(payload.OriginalTopic), payload.Size),
		Payload:        string(encoded),
		TraceID:        cmp.Or(carried.traceID, noticeID),
		HolderEpoch:    carried.holderEpoch,
		Role:           carried.role,
	}
	if err := notice.Validate(); err != nil {
		return nil, fmt.Errorf("route: the word for the message at %d: %w", msg.Seq, err)
	}
	return json.Marshal(notice)
}

func epochText(epoch *int64) string {
	if epoch == nil {
		return ""
	}
	return strconv.FormatInt(*epoch, 10)
}

func wordField(text string) string {
	return contracts.OneLineSummary(strings.TrimSpace(text))
}

func wordRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	if utf8.RuneCountInString(owner) > ownerRunes || utf8.RuneCountInString(name) > repoNameRunes {
		return ""
	}
	return repo
}
