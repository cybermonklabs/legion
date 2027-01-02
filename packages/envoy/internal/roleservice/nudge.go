package roleservice

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	wakeKeyName = "wake-key"
	wakeKeySize = 32
	wakeKeyAge  = time.Minute

	legionWakes = contracts.LegionNoticeTopicPrefix + "wake"
	laneWakeID  = "legion.wake.lane."
)

type wakeSecret struct {
	mu     sync.Mutex
	key    []byte
	readAt time.Time
}

func (s *wakeSecret) at(now time.Time) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if age := now.Sub(s.readAt); age < 0 || age >= wakeKeyAge {
		return nil
	}
	return s.key
}

func (s *wakeSecret) keep(key []byte, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key, s.readAt = key, now
}

func (e *Engine) wakeKey(ctx context.Context) ([]byte, error) {
	now := e.now()
	if key := e.wake.at(now); key != nil {
		return key, nil
	}
	for range writeTries {
		record, err := e.stores.Links.Read(ctx, wakeKeyName)
		if err != nil {
			return nil, fmt.Errorf("the secret of the wakes: %w", err)
		}
		key := record.Value
		if !record.Found {
			key = make([]byte, wakeKeySize)
			_, _ = rand.Read(key)
			landed, err := e.stores.Links.Write(ctx, wakeKeyName, key, record.Revision)
			if err != nil {
				return nil, fmt.Errorf("the secret of the wakes: %w", err)
			}
			if !landed {
				continue
			}
		}
		if len(key) != wakeKeySize {
			return nil, fmt.Errorf("the secret of the wakes has %d bytes", len(key))
		}
		e.wake.keep(key, now)
		return key, nil
	}
	return nil, errContended
}

func (e *Engine) nudge(ctx context.Context, f rolelease.Facts, mail []rolelease.Unread) error {
	key, err := e.wakeKey(ctx)
	n := rolelease.NudgeFor(f, mail, e.public(ctx), key)
	switch {
	case n == nil:
		return nil
	case n.Kind == rolelease.NudgePush:
		return e.push(ctx, *n)
	case n.Kind == rolelease.NudgeListener:
		return e.tellListeners(ctx, *n)
	case err != nil:
		return err
	}
	return e.wakeRole(ctx, *n, f.Now)
}

func (e *Engine) push(ctx context.Context, n rolelease.Nudge) error {
	subject, err := native.SessionLiveSubject(n.Session, n.Context)
	if err != nil {
		return err
	}
	body, err := native.EncodeRolePush(native.RolePush{Role: n.Role.Name, HolderEpoch: n.Epoch})
	if err != nil {
		return err
	}
	return e.stores.Notices.Push(ctx, subject, body)
}

func (e *Engine) tellListeners(ctx context.Context, n rolelease.Nudge) error {
	body, err := native.EncodeRolePassMail(native.RolePassMail{
		HeldRole: native.HeldRole{Role: n.Role.Name, Project: n.Role.Project, HolderEpoch: n.Epoch}, Session: n.Session,
	})
	if err != nil {
		return err
	}
	return e.stores.Notices.Push(ctx, native.RolePassMailSubject, body)
}

func (e *Engine) wakeSubjects(ctx context.Context, role rolelease.Role) ([]string, error) {
	public := rolelease.Yes
	if role.Project != contracts.NoProject {
		public = e.stores.Projects.Public(ctx, role.Project)
	}
	switch {
	case public == rolelease.Unknown:
		return nil, errProject
	case public == rolelease.Yes && contracts.RoleProject(role.Name) == contracts.NoProject:
		return []string{legionWakes}, nil
	}
	lane, err := listenerwire.ProjectWakeSubject(role.Project, public == rolelease.No)
	if public == rolelease.No {
		return []string{lane}, err
	}
	return []string{legionWakes, lane}, err
}

func (e *Engine) wakeRole(ctx context.Context, n rolelease.Nudge, now time.Time) error {
	subjects, err := e.wakeSubjects(ctx, n.Role)
	if err != nil {
		return err
	}
	report := listenerwire.LegionWakeReport{Kind: listenerwire.WakeKindRole, Role: n.Role.Key(), At: now.UnixMilli(), Kept: true}
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	eventID := id.Keyed(n.ID)
	for _, subject := range subjects {
		body, err := json.Marshal(contracts.Envelope{
			EventID: eventID, Source: "envoy", SourceEventID: eventID, Topic: subject, DedupeKey: n.ID, IssuedAt: report.At,
			PayloadSummary: "legion wake: " + report.Kind + " " + report.Role, Payload: string(payload), TraceID: eventID,
		})
		if err != nil {
			return err
		}
		noticeID := n.ID
		if subject != legionWakes {
			// The server can show a stored id to a client that may not read the subject, which can name a private project.
			noticeID = laneWakeID + id.Keyed(n.ID+":"+subject)
		}
		if err := e.stores.Notices.Store(ctx, subject, noticeID, body); err != nil {
			return err
		}
	}
	return nil
}
