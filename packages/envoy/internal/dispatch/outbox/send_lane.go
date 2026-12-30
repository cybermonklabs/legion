package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	visibilityReadingLife = 5 * time.Second
	visibilityReadings    = 3
)

var (
	errWakeSourceHidden = fmt.Errorf("%w: the event behind this wake belongs to a project that is private now", bus.ErrUnsent)
	errVisibilityUnread = fmt.Errorf("%w: the visibility of the event's project is not known", bus.ErrUnsent)
)

type ownerLane struct {
	project string
	source  string
}

func wakeLane(source, target string) *ownerLane {
	if source == target {
		return &ownerLane{project: target}
	}
	return &ownerLane{project: target, source: source}
}

type visibilityReading struct {
	projects map[string]access.ProjectPrivacy
	until    time.Time
	window   bus.Sender
}

func takesPrivateLane(projects map[string]access.ProjectPrivacy, project string) (bool, error) {
	says, known := projects[project]
	if !known {
		return false, fmt.Errorf("no visibility is stored for project %q", project)
	}
	return says.Private || !says.Explained(), nil
}

func (r *visibilityReading) private(project string) (bool, error) {
	private, err := takesPrivateLane(r.projects, project)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errVisibilityUnread, err)
	}
	return private, nil
}

func (r *visibilityReading) decide(lane ownerLane) (bool, error) {
	if lane.source != "" {
		hidden, err := r.private(lane.source)
		if err != nil {
			return false, err
		}
		if hidden {
			return false, errWakeSourceHidden
		}
	}
	return r.private(lane.project)
}

type ownerLanes struct {
	deps     Deps
	batch    bus.Sender
	projects map[string]int64
	reading  *visibilityReading
	unread   error
	windows  []bus.Sender
}

func newOwnerLanes(deps Deps, batch bus.Sender, chains []*chain) *ownerLanes {
	lanes := &ownerLanes{deps: deps, batch: batch, projects: map[string]int64{}}
	for _, c := range chains {
		for _, send := range c.sends {
			if lane := send.dest.lane; lane != nil {
				lanes.projects[lane.project] = 0
				if lane.source != "" {
					lanes.projects[lane.source] = 0
				}
				if send.event.privacyUnread != nil {
					lanes.unread = send.event.privacyUnread
				}
			}
		}
	}
	return lanes
}

func (d Deps) readVisibility(ctx context.Context, projects map[string]int64) (map[string]access.ProjectPrivacy, error) {
	bounded, cancel := context.WithTimeout(ctx, publisherHoldOptions.Renew)
	defer cancel()
	read, err := access.ReadPrivacy(bounded, d.Store.Pool, projects)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errVisibilityUnread, err)
	}
	return read, nil
}

func (l *ownerLanes) read(ctx context.Context) (*visibilityReading, error) {
	if l.reading != nil && l.deps.laneNow().Before(l.reading.until) {
		return l.reading, nil
	}
	if _, refused := l.batch.BatchRefusals(nil); refused != nil {
		return nil, refused
	}
	if l.unread != nil {
		return nil, l.unread
	}
	reading := &visibilityReading{}
	if err := l.deps.lanes.statement(func() error {
		reading.until = l.deps.laneNow().Add(visibilityReadingLife)
		var err error
		reading.projects, err = l.deps.readVisibility(ctx, l.projects)
		return err
	}); err != nil {
		l.unread = err
		return nil, err
	}
	reading.window = l.deps.Publisher.WindowUntil(func() time.Time {
		if held := l.deps.holdDeadline; held != nil {
			if deadline := held(); deadline.Before(reading.until) {
				return deadline
			}
		}
		return reading.until
	})
	l.reading, l.windows = reading, append(l.windows, reading.window)
	return reading, nil
}

func (l *ownerLanes) expired(send *chainSend, err error) bool {
	if send.reading == nil || !errors.Is(err, bus.ErrWindowDeadline) {
		return false
	}
	now := l.deps.laneNow()
	return !now.Before(send.reading.until) && (l.deps.holdDeadline == nil || now.Before(l.deps.holdDeadline()))
}

func (l *ownerLanes) stop() {
	for _, window := range l.windows {
		window.Stop()
	}
	l.batch.Stop()
}

func (l *ownerLanes) place(ctx context.Context, c *chain, window int) error {
	reading, err := l.read(ctx)
	if err != nil {
		c.sends[c.next].reading = nil
		return err
	}
	for i := c.next; i < len(c.sends) && i < c.next+window; i++ {
		send := c.sends[i]
		if send.dest.lane == nil || send.reading == reading {
			continue
		}
		private, err := reading.decide(*send.dest.lane)
		taken := private && send.privateCopyTaken()
		if err != nil || taken {
			send.reading = nil
			if i != c.next {
				return nil
			}
			if taken {
				send.state = skipped
			}
			return err
		}
		send.reading = reading
		if send.tellsItsEvent() {
			says := reading.projects[send.dest.lane.project]
			send.stamp = &says
		}
		if private {
			i -= c.makePrivate(i)
		} else {
			i += c.makePublic(i)
		}
	}
	return nil
}

func (s *chainSend) tellsItsEvent() bool {
	return s.dest.envelope == nil && s.event.record == nil
}

func (s *chainSend) publicIssueSubjects() (legacy, canonical string, ok bool) {
	event := s.event.event
	if !s.tellsItsEvent() || event.IssueKey == nil || event.ArtifactID != nil {
		return "", "", false
	}
	return contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type),
		contracts.DispatchIssueSubject(s.dest.lane.project, *event.IssueKey, event.Type), true
}

func (s *chainSend) privateCopyTaken() bool {
	legacy, canonical, ok := s.publicIssueSubjects()
	return ok && s.dest.subject == legacy && s.event.delivered.has(canonical)
}

func (c *chain) makePrivate(i int) (dropped int) {
	send := c.sends[i]
	subject := contracts.PublicForm(send.dest.subject)
	if legacy, canonical, ok := send.publicIssueSubjects(); ok && subject == legacy {
		if i+1 < len(c.sends) && c.sends[i+1].event == send.event {
			send.event.dropSend(send)
			c.sends = slices.Delete(c.sends, i, i+1)
			if i < c.alone {
				c.alone--
			}
			return 1
		}
		subject = canonical
	}
	send.event.moveSend(send, contracts.PrivateSubject(send.dest.lane.project, subject))
	return 0
}

func (c *chain) makePublic(i int) (added int) {
	send := c.sends[i]
	public := contracts.PublicForm(send.dest.subject)
	if public == send.dest.subject {
		return 0
	}
	send.event.moveSend(send, public)
	legacy, _, ok := send.publicIssueSubjects()
	if !ok || send.event.delivered.has(legacy) ||
		slices.ContainsFunc(send.event.sends, func(other *chainSend) bool { return other.dest.subject == legacy }) {
		return 0
	}
	twin := &chainSend{event: send.event, dest: send.dest.movedTo(legacy), after: send.after, reading: send.reading, stamp: send.stamp}
	send.event.addSendBefore(send, twin)
	c.sends = slices.Insert(c.sends, i, twin)
	if i < c.alone {
		c.alone++
	}
	return 1
}

func (d destination) movedTo(subject string) destination {
	if d.id == d.subject {
		d.id = subject
	}
	d.subject = subject
	return d
}

func (e *batchEvent) destinationIndex(subject string) int {
	return slices.IndexFunc(e.destinationsOf, func(dest destination) bool { return dest.subject == subject })
}

func (e *batchEvent) moveSend(send *chainSend, subject string) {
	if i := e.destinationIndex(send.dest.subject); i >= 0 {
		e.destinationsOf[i] = e.destinationsOf[i].movedTo(subject)
	}
	send.dest = send.dest.movedTo(subject)
}

func (e *batchEvent) dropSend(send *chainSend) {
	if i := e.destinationIndex(send.dest.subject); i >= 0 {
		e.destinationsOf = slices.Delete(e.destinationsOf, i, i+1)
	}
	e.sends = slices.DeleteFunc(e.sends, func(other *chainSend) bool { return other == send })
}

func (e *batchEvent) addSendBefore(send, added *chainSend) {
	if i := e.destinationIndex(send.dest.subject); i >= 0 {
		e.destinationsOf = slices.Insert(e.destinationsOf, i, added.dest)
	}
	if i := slices.Index(e.sends, send); i >= 0 {
		e.sends = slices.Insert(e.sends, i, added)
	}
}

func stampedFrame(frame string, says access.ProjectPrivacy) string {
	visibility := model.ProjectPublic
	if says.Private {
		visibility = model.ProjectPrivate
	}
	return strings.TrimSuffix(frame, "}") + fmt.Sprintf(`,"sent_visibility":%q,"sent_revision":%d}`, visibility, says.Newest)
}
