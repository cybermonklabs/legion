package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type profileWebhookRuntime struct {
	mu        sync.Mutex
	originals map[int]*profileSlackOriginal
}

type profileSlackOriginal struct {
	hook                 ProfileWebhook
	id                   string
	raw                  []byte
	digest               string
	sent, answered       time.Time
	stored               StoredMessage
	remaining, attempted int
	complete             bool
	refused              *dependentError
}

type profileWebhookAttempt struct {
	Serial             int            `json:"serial"`
	Original           int            `json:"original"`
	Retry              int            `json:"retry"`
	EventID            string         `json:"event_id"`
	Subject            string         `json:"subject"`
	BodySHA256         string         `json:"body_sha256"`
	BodyBytes          int            `json:"body_bytes"`
	ScheduledAt        *time.Time     `json:"scheduled_at"`
	SentAt             *time.Time     `json:"sent_at"`
	AnsweredAt         *time.Time     `json:"answered_at"`
	Status             int            `json:"status"`
	OriginalAnsweredAt *time.Time     `json:"original_answered_at"`
	OriginalStored     *StoredMessage `json:"original_stored"`
	DuplicateWindow    time.Duration  `json:"duplicate_window_ns"`
	WindowReadAt       *time.Time     `json:"window_read_at"`
	Phase              *string        `json:"phase"`
	Step               *int           `json:"step"`
	Error              string         `json:"error,omitempty"`
}

func (w *loadWorkload) profileSlackWebhook(ctx context.Context, client *listenerclient.Client, hook ProfileWebhook) (err error) {
	recipe, began := hook.recipe, time.Now()
	attempt := profileWebhookAttempt{Serial: recipe.serial, Original: recipe.retryOf}
	if due, ok := ctx.Value(scheduledAtKey{}).(time.Time); ok {
		attempt.ScheduledAt = &due
	}
	if scope, ok := ctx.Value(answerScopeKey{}).(answerScope); ok {
		attempt.Phase, attempt.Step = new(scope.phase), new(scope.step)
	}
	defer func() {
		if err != nil {
			attempt.Error = err.Error()
		}
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerPartBound)
		defer cancel()
		err = errors.Join(err, w.emit(recordCtx, "profile_webhook_attempt", attempt))
	}()
	if hook.Route != "slack" || hook.Event != "event_callback" || recipe.serial <= 0 || recipe.target <= 0 || recipe.action != "" {
		return errors.New("profile webhook: linked callback has an invalid Slack identity")
	}
	var original *profileSlackOriginal
	if recipe.retryOf != 0 {
		w.profileWebhooks.mu.Lock()
		original = w.profileWebhooks.originals[recipe.retryOf]
		if original != nil {
			original.attempted++
			attempt.Retry = original.attempted
			original.remaining--
			if original.remaining == 0 {
				delete(w.profileWebhooks.originals, recipe.retryOf)
			}
		}
		w.profileWebhooks.mu.Unlock()
		if original == nil {
			return fmt.Errorf("profile webhook: retry %d has no recorded original %d", recipe.serial, recipe.retryOf)
		}
		if !original.complete {
			return fmt.Errorf("profile webhook: retry %d original %d has not completed", recipe.serial, recipe.retryOf)
		}
		if original.refused != nil {
			return original.refused
		}
		if recipe.notifying || recipe.retries != 0 || original.hook.Route != hook.Route || original.hook.Event != hook.Event ||
			original.hook.recipe.target != recipe.target || original.hook.recipe.action != recipe.action || original.hook.At >= hook.At {
			return errors.New("profile webhook: retry changes its original callback identity or order")
		}
		if original.remaining < 0 || sha256Hex(original.raw) != original.digest {
			return errors.New("profile webhook: retry changed or exhausted its original body")
		}
		attempt.OriginalAnsweredAt, attempt.OriginalStored = &original.answered, &original.stored
	} else {
		if !recipe.notifying || recipe.retries < 0 || recipe.retries > 3 {
			return errors.New("profile webhook: Slack callback has no supported original recipe")
		}
		original = &profileSlackOriginal{hook: hook, id: uuid.NewString(), remaining: recipe.retries}
		original.raw, err = profileWebhookPayload(hook, original.id, time.Now().UTC())
		if err != nil {
			return err
		}
		original.digest = sha256Hex(original.raw)
		if recipe.retries > 0 {
			w.profileWebhooks.mu.Lock()
			if w.profileWebhooks.originals == nil {
				w.profileWebhooks.originals = map[int]*profileSlackOriginal{}
			}
			_, duplicate := w.profileWebhooks.originals[recipe.serial]
			if !duplicate {
				w.profileWebhooks.originals[recipe.serial] = original
			}
			w.profileWebhooks.mu.Unlock()
			if duplicate {
				return errors.New("profile webhook: original identity was already sent")
			}
			defer func() {
				w.profileWebhooks.mu.Lock()
				defer w.profileWebhooks.mu.Unlock()
				original.complete = true
				if err != nil {
					original.refused = &dependentError{cause: refusedCause(ctx, actionWebhook, began, err),
						error: fmt.Errorf("profile webhook: the retries of original %d were not sent, since it was refused: %w", recipe.serial, err)}
				}
			}()
		}
	}
	attempt.EventID, attempt.Subject = original.id, contracts.SlackSubject("TPROFILE", fmt.Sprintf("C%d", recipe.target), "message")
	attempt.BodySHA256, attempt.BodyBytes = original.digest, len(original.raw)
	if recipe.retryOf != 0 || recipe.retries > 0 {
		if w.legacy == nil {
			return errors.New("profile webhook: notification stream is unavailable for duplicate-window evidence")
		}
		info, readErr := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
		if readErr != nil {
			return fmt.Errorf("profile webhook: read notification duplicate window: %w", readErr)
		}
		at := time.Now().UTC()
		attempt.WindowReadAt, attempt.DuplicateWindow = &at, info.Config.Duplicates
		if info.Config.Duplicates <= 0 {
			return errors.New("profile webhook: notification stream has no duplicate window")
		}
		if recipe.retryOf != 0 && hook.At-original.hook.At >= info.Config.Duplicates {
			return errors.New("profile webhook: scheduled retry exceeds the actual duplicate window")
		}
	}
	at := time.Now().UTC()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("profile webhook: callback missed its phase: %w", err)
	}
	if recipe.retryOf != 0 && (!original.answered.Before(at) || original.stored.StoredAt.IsZero() || !at.Before(original.stored.StoredAt.Add(attempt.DuplicateWindow))) {
		return errors.New("profile webhook: retry missed its original completion or duplicate window")
	}
	fence := w.tracker.LastObservedSeq()
	attempt.SentAt = &at
	w.tracker.RecordWebhookDelivery(at, hook.Route, hook.Event)
	status, answered, sendErr := w.postWebhook(ctx, client, hook, original.id, original.raw, at, attempt.Retry)
	attempt.Status, attempt.AnsweredAt = status, &answered
	if recipe.retryOf == 0 {
		original.sent, original.answered = at, answered
	}
	if sendErr != nil {
		return sendErr
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("profile webhook: callback completion missed its phase: %w", err)
	}
	if recipe.retries > 0 {
		stored, readErr := w.markedStored(ctx, fence, original.id, func(subject string) bool { return subject == attempt.Subject })
		if readErr != nil {
			return fmt.Errorf("profile webhook: confirm original store: %w", readErr)
		}
		if len(stored) != 1 {
			return fmt.Errorf("profile webhook: original has %d stored copies, want one", len(stored))
		}
		message, readErr := w.legacy.GetMsg(bus.Stream, stored[0].StreamSeq, nats.Context(ctx))
		if readErr != nil {
			return namedRequest(fmt.Sprintf("read stored message %d", stored[0].StreamSeq), readErr)
		}
		var envelope contracts.Envelope
		if json.Unmarshal(message.Data, &envelope) != nil || envelope.Validate() != nil || envelope.Source != "slack" || envelope.SourceEventID != original.id || envelope.Topic != attempt.Subject || envelope.DedupeKey != "slack."+original.id {
			return errors.New("profile webhook: original store changed its callback identity")
		}
		original.stored = stored[0]
		attempt.OriginalStored = &original.stored
	}
	if recipe.retryOf != 0 && !answered.Before(original.stored.StoredAt.Add(attempt.DuplicateWindow)) {
		return errors.New("profile webhook: retry completion missed the duplicate window")
	}
	return nil
}
