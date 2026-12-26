package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

type recallObserveWriterIntervals struct {
	Schema    string                           `json:"schema"`
	Attempt   string                           `json:"attempt"`
	ClaimUID  string                           `json:"claim_uid"`
	Intervals map[string]recallObserveInterval `json:"intervals"`
}

func newRecallObserveIntervals(bounds recallObserveBounds) map[string]recallObserveInterval {
	result := make(map[string]recallObserveInterval, len(recallObserveIntervalNames))
	for name, limit := range bounds.values() {
		result[name] = recallObserveInterval{Limit: limit, Status: "unobserved"}
	}
	return result
}

func validateRecallObserveInterval(name string, interval recallObserveInterval, r recallObserveRequest) error {
	if interval.Limit != r.Bounds.values()[name] || interval.Limit <= 0 || !observationOneOf(interval.Status, "unobserved", "running", "completed", "incomplete", "failed", "bound_exceeded", "not_needed") {
		return errors.New("invalid observation interval limit or status")
	}
	if interval.Status == "unobserved" || interval.Status == "not_needed" {
		if interval.StartedAt != nil || interval.EndedAt != nil {
			return errors.New("unobserved interval has fabricated times")
		}
		return nil
	}
	if interval.StartedAt == nil || interval.StartedAt.IsZero() || interval.StartedAt.After(r.ApprovedUntil) {
		return errors.New("observation interval lacks a valid actual start")
	}
	if interval.EndedAt == nil {
		if interval.Status == "completed" || interval.Status == "failed" || interval.Status == "bound_exceeded" {
			return errors.New("ended interval lacks its actual end")
		}
		return nil
	}
	if interval.EndedAt.Before(*interval.StartedAt) {
		return errors.New("observation interval ends before its actual start")
	}
	if interval.Status == "completed" && (interval.EndedAt.Sub(*interval.StartedAt) > time.Duration(interval.Limit) || interval.EndedAt.After(r.ApprovedUntil)) {
		return errors.New("observation interval falsely completed beyond its bound")
	}
	return nil
}

func mergeRecallObserveWriterIntervals(dir string, r recallObserveRequest, intervals map[string]recallObserveInterval) error {
	var retained recallObserveWriterIntervals
	if _, err := readRecallDispositionJSON(filepath.Join(dir, "outcome/intervals.json"), &retained); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.New("retained observation intervals cannot be read")
	}
	if retained.Schema != "recall-observation-intervals-v1" || retained.Attempt != r.Attempt || retained.ClaimUID != r.ClaimUID {
		return errors.New("retained writer intervals belong to another attempt or original claim")
	}
	for name, actual := range retained.Intervals {
		if !observationOneOf(name, "transfer", "readiness", "observation_work", "cooperative_stop", "escalation", "backend_confirmation", "terminal_persistence") || actual.Source != "writer" {
			return errors.New("writer supplied a manager interval or unknown source")
		}
		if err := validateRecallObserveInterval(name, actual, r); err != nil {
			return err
		}
		if actual.Status == "running" {
			actual.Status = "incomplete"
		}
		if name == "transfer" || name == "readiness" || name == "terminal_persistence" {
			manager := intervals[name]
			if manager.StartedAt != nil && (actual.StartedAt == nil || manager.StartedAt.Before(*actual.StartedAt)) {
				actual.StartedAt = manager.StartedAt
			}
			if manager.EndedAt != nil && (actual.EndedAt == nil || manager.EndedAt.After(*actual.EndedAt)) {
				actual.EndedAt = manager.EndedAt
			}
			if manager.Status != "unobserved" && manager.Status != "completed" {
				actual.Status = "incomplete"
			}
			actual.Source = "writer_and_manager"
		}
		if actual.StartedAt != nil && actual.EndedAt != nil && (actual.EndedAt.Sub(*actual.StartedAt) > time.Duration(actual.Limit) || actual.EndedAt.After(r.ApprovedUntil)) {
			actual.Status = "bound_exceeded"
		}
		intervals[name] = actual
	}
	return nil
}
