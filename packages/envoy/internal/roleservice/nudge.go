package roleservice

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	wakeKeyName = "wake-key"
	wakeKeySize = 32
	wakeKeyAge  = time.Minute

	legionWakes = contracts.LegionNoticeTopicPrefix + "wake"
)

// wakeSecret keeps the last answer of wakeKey.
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

// wakeKey is the secret of the ids that this service gives its wakes. Every replica has the same one, or
// each of them would wake an agent of its own.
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

// nudge tells the holder of a role, its owner or the Legion daemons that this mail waits. A push needs
// no secret, so it goes out also while nobody can read that.
func (e *Engine) nudge(ctx context.Context, f rolelease.Facts, mail []rolelease.Unread) error {
	key, keyErr := e.wakeKey(ctx)
	var errs []error
	for _, n := range rolelease.Nudges(f, mail, e.public(ctx), key) {
		switch {
		case n.Kind == rolelease.NudgePush:
			errs = append(errs, e.push(ctx, n))
		case keyErr != nil:
			errs = append(errs, keyErr)
		case n.Kind == rolelease.NudgeOwner:
			errs = append(errs, e.wakeOwner(ctx, n))
		default:
			errs = append(errs, e.wakeRole(ctx, n, f.Now))
		}
	}
	return errors.Join(errs...)
}

type rolePush struct {
	Protocol    int    `json:"protocol"`
	Role        string `json:"role"`
	HolderEpoch uint64 `json:"holder_epoch"`
}

func (e *Engine) push(ctx context.Context, n rolelease.Nudge) error {
	subject, err := native.SessionLiveSubject(n.Session, n.Context)
	if err != nil {
		return err
	}
	body, err := json.Marshal(rolePush{Protocol: native.RoleCallProtocol, Role: n.Role.Name, HolderEpoch: n.Epoch})
	if err != nil {
		return err
	}
	return e.stores.Notices.Push(ctx, subject, body)
}

func (e *Engine) wakeOwner(ctx context.Context, n rolelease.Nudge) error {
	body, err := native.EncodeLaneMessage(native.LaneMessage{MarkedMail: &native.MarkedMail{Session: n.Session, OldestWaitingAt: n.Since}})
	if err != nil {
		return err
	}
	return e.stores.Notices.Store(ctx, n.Lane, n.ID, body)
}

// wakeReport is the report of a listener to the Legion daemons (cmd/listener/wake.go).
type wakeReport struct {
	Kind string `json:"kind"`
	Role string `json:"role"`
	At   int64  `json:"at"`
	Kept bool   `json:"kept"`
}

// wakeSubjects are where the daemons that may know the role read. Every daemon reads the shared subject,
// so a role of a private project goes to the lane of that project alone.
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
	report := wakeReport{Kind: "role_message", Role: n.Role.Key(), At: now.UnixMilli(), Kept: true}
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	eventID := rolenotice.KeyedEventID(n.ID)
	for _, subject := range subjects {
		body, err := json.Marshal(contracts.Envelope{
			EventID: eventID, Source: "envoy", SourceEventID: eventID, Topic: subject, DedupeKey: n.ID, IssuedAt: report.At,
			PayloadSummary: "legion wake: " + report.Kind + " " + report.Role, Payload: string(payload), TraceID: eventID,
		})
		if err != nil {
			return err
		}
		id := n.ID
		if subject != legionWakes {
			id += ":" + subject
		}
		if err := e.stores.Notices.Store(ctx, subject, id, body); err != nil {
			return err
		}
	}
	return nil
}
