package cijobs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Request charges survive independently of the answer cursor. A process can die after GitHub
// charged an admitted read but before the response, part, or progress checkpoint was saved.
type requestCharges struct {
	Pace              PaceState `json:"pace"`
	PodID             string    `json:"pod_id"`
	Unclean           bool      `json:"unclean"`
	RecoveryNotBefore time.Time `json:"recovery_not_before,omitzero"`
	Seq               uint64    `json:"seq"`
}

func (e *Engine) pod() string {
	if e.PodID != "" {
		return e.PodID
	}
	if uid := os.Getenv("POD_UID"); uid != "" {
		return uid
	}
	name, _ := os.Hostname()
	return name
}
func (e *Engine) saveCharges(dir, id string, c *requestCharges) error {
	return atomicJSON(filepath.Join(dir, "ci-request-charges-"+id+".json"), c)
}
func (e *Engine) charges(dir, id string, base PaceState, seq uint64, previousPod string, unclean, imported bool) (requestCharges, error) {
	c := requestCharges{Pace: base, Seq: seq, PodID: previousPod, Unclean: unclean}
	raw, err := os.ReadFile(filepath.Join(dir, "ci-request-charges-"+id+".json"))
	missing := errors.Is(err, os.ErrNotExist)
	if err == nil {
		if err = json.Unmarshal(raw, &c); err != nil {
			return c, err
		}
		if seq > c.Seq {
			prior := c.Pace
			c.Pace = base
			copyRecovery(&c.Pace, prior)
		} else if base.ResetAt.Equal(c.Pace.ResetAt) {
			c.Pace.OwnCalls = max(c.Pace.OwnCalls, base.OwnCalls)
			if base.RemainingKnown && (!c.Pace.RemainingKnown || base.Remaining < c.Pace.Remaining) {
				c.Pace.Remaining = base.Remaining
				c.Pace.RemainingKnown = true
			}
		}
		c.Seq = max(c.Seq, seq)
		copyRecovery(&c.Pace, base)
		if base.Stopped {
			c.Pace.Stopped = true
			c.Pace.StopAnswer = base.StopAnswer
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	pod := e.pod()
	if imported || missing && (seq > 0 || base.OwnCalls > 0) || c.Unclean || unclean || c.PodID != "" && c.PodID != pod || previousPod != "" && previousPod != pod {
		p := NewPacer(e.clock, c.Pace)
		p.ResumeFromUpload()
		until := p.State.PauseUntil
		if c.Pace.ResetAt.After(until) {
			until = c.Pace.ResetAt
		}
		if c.RecoveryNotBefore.After(until) {
			until = c.RecoveryNotBefore
		}
		c.RecoveryNotBefore = until
		p.State.PauseUntil = until
		c.Pace = p.State
		c.Unclean = false
	}
	c.PodID = pod
	return c, e.saveCharges(dir, id, &c)
}
func (e *Engine) admit(dir, id string, c *requestCharges, p *Pacer) error {
	c.Unclean = true
	c.Pace = p.State
	c.Pace.OwnCalls++
	if c.Pace.ResetAt.IsZero() {
		c.Pace.ResetAt = e.clock().Add(time.Hour)
	}
	return e.saveCharges(dir, id, c)
}
func (e *Engine) accounted(dir, id string, c *requestCharges, p *Pacer) error {
	c.Pace = p.State
	return e.saveCharges(dir, id, c)
}
func (e *Engine) cleanCharges(dir, id string, c *requestCharges, p *Pacer) error {
	c.Pace = p.State
	c.Unclean = false
	return e.saveCharges(dir, id, c)
}

func copyRecovery(dst *PaceState, src PaceState) {
	if src.PauseUntil.After(dst.PauseUntil) {
		dst.PauseUntil = src.PauseUntil
		dst.PauseReason = src.PauseReason
	}
	if src.UploadResumeUntil.After(dst.UploadResumeUntil) {
		dst.UploadResumeUntil = src.UploadResumeUntil
	}
	if src.ResumedFromUploadAt.After(dst.ResumedFromUploadAt) {
		dst.ResumedFromUploadAt = src.ResumedFromUploadAt
	}
}
