package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const podsWindowDeletedFile = "pods-window-deleted.json"

const measurePodsDisturbed = "pods.disturbed"

// replacedPod is a pod of a fixed name, as a StatefulSet's is, that the window's end lists under another
// UID than its start. At is its DELETED event's time where the run watched one.
type replacedPod struct {
	Pod string     `json:"pod"`
	At  *time.Time `json:"at,omitempty"`
}

func replacedPodsOf(start, end kubePodList) []replacedPod {
	var out []replacedPod
	for _, before := range start.Items {
		named := func(p kubePod) bool { return p.Metadata.Name == before.Metadata.Name }
		same := func(p kubePod) bool { return named(p) && p.Metadata.UID == before.Metadata.UID }
		if slices.ContainsFunc(end.Items, named) && !slices.ContainsFunc(end.Items, same) {
			out = append(out, replacedPod{Pod: before.Metadata.Name})
		}
	}
	return out
}

// disturbedMeasures fails a run whose pod the cluster took in the measured window, though the pod that
// replaced it restarted nothing: it began with a cold memory and without the first one's files.
func (in judgeInput) disturbedMeasures() []measure {
	d := in.DisturbedPods
	var replaced []replacedPod
	if in.Restarts != nil {
		replaced = in.Restarts.Replaced
	}
	if d == nil && len(replaced) == 0 {
		return nil
	}
	var lost, unplaced []string
	named := map[string]bool{}
	if d != nil {
		for _, p := range d.Pods {
			why := cmp.Or(p.Reason, "no reason")
			if p.Message != "" {
				why += ": " + p.Message
			}
			switch p.Place {
			case disturbedWindow:
				named[p.Pod] = true
				lost = append(lost, fmt.Sprintf("%s at %s, +%.0f s (%s)", p.Pod, p.At.UTC().Format(time.RFC3339), p.Seconds, why))
			case "":
				unplaced = append(unplaced, fmt.Sprintf("%s (%s)", p.Pod, why))
			}
		}
	}
	for _, r := range replaced {
		if named[r.Pod] {
			continue
		}
		at := "at a time that the run did not see"
		if r.At != nil {
			at = "at " + r.At.UTC().Format(time.RFC3339)
		}
		named[r.Pod] = true
		lost = append(lost, fmt.Sprintf("%s %s (another pod has its name at the window's end; no event that the run read gives the reason)", r.Pod, at))
	}
	m := atMostMeasure(measurePodsDisturbed, float64(len(named)), 0, unitCount)
	m.Reason = strings.Join(lost, "; ")
	unmeasured := func(gated bool, reason string) []measure {
		m.Value, m.State, m.Gated, m.Reason = nil, measureUnmeasured, gated, reason
		return []measure{m}
	}
	switch {
	case len(lost) > 0:
	case d.Unmeasured != "":
		return unmeasured(false, d.Unmeasured)
	case len(unplaced) > 0:
		return unmeasured(true, "the run's record gives no time for the loss of "+strings.Join(unplaced, "; "))
	case d.EventsUnread != "":
		return unmeasured(false, "the namespace's pod events, which alone name a pod that was deleted outright, were not read: "+d.EventsUnread)
	}
	return []measure{m}
}

type podDeletionRecord struct {
	ResourceVersion string             `json:"resource_version"`
	Complete        bool               `json:"complete"`
	Error           string             `json:"error,omitempty"`
	Events          []podDeletionEvent `json:"events"`
}

type podDeletionEvent struct {
	At     time.Time `json:"at"`
	Type   string    `json:"type"`
	Object kubePod   `json:"object"`
}

func podStatusesComplete(start, end kubePod) bool {
	if len(start.Status.ContainerStatuses) == 0 {
		return false
	}
	for _, before := range start.Status.ContainerStatuses {
		i := slices.IndexFunc(end.Status.ContainerStatuses, func(after kubeContainerStatus) bool { return after.Name == before.Name })
		if i < 0 || end.Status.ContainerStatuses[i].RestartCount < before.RestartCount {
			return false
		}
	}
	return true
}

func restartsWithDeletedPods(step string, start, end kubePodList, ws, we time.Time) podRestarts {
	observed := podRestartsOf(start, end)
	observed.Replaced = replacedPodsOf(start, end)
	if len(observed.Gone) == 0 {
		return observed
	}
	record, found, err := readStepFile[podDeletionRecord](filepath.Join(step, podsWindowDeletedFile), "deleted pods", "a deleted-pod watch record", true)
	if err != nil || !found {
		observed.DeletionEvidence = podsWindowDeletedFile + " is missing or unreadable"
		if err != nil {
			observed.DeletionEvidence += ": " + err.Error()
		}
		return observed
	}
	complete := record.Complete && record.Error == "" && record.ResourceVersion != "" && record.ResourceVersion == start.Metadata.ResourceVersion
	if ws.IsZero() || !we.After(ws) {
		observed.DeletionEvidence = podsWindowDeletedFile + " cannot be placed without the measured window"
		return observed
	}
	augmented := end
	augmented.Items = slices.Clone(end.Items)
	var supplemented []string
	for _, before := range start.Items {
		if before.Metadata.UID == "" || !slices.Contains(observed.Gone, before.Metadata.Name) {
			continue
		}
		var terminal *podDeletionEvent
		for i := range record.Events {
			event := &record.Events[i]
			if event.Type != "DELETED" || event.At.Before(ws) || !event.At.Before(we) || event.Object.Metadata.Name != before.Metadata.Name || event.Object.Metadata.UID != before.Metadata.UID || !podStatusesComplete(before, event.Object) {
				continue
			}
			if terminal == nil || event.At.After(terminal.At) {
				terminal = event
			}
		}
		if terminal == nil {
			continue
		}
		identity := func(p kubePod) bool {
			return p.Metadata.Name == before.Metadata.Name && p.Metadata.UID == before.Metadata.UID
		}
		if i := slices.IndexFunc(augmented.Items, identity); i >= 0 {
			augmented.Items[i] = terminal.Object
		} else {
			augmented.Items = append(augmented.Items, terminal.Object)
		}
		supplemented = append(supplemented, before.Metadata.Name)
		if i := slices.IndexFunc(observed.Replaced, func(r replacedPod) bool { return r.Pod == before.Metadata.Name }); i >= 0 {
			observed.Replaced[i].At = &terminal.At
		}
	}
	result := podRestartsOf(start, augmented)
	result.Replaced = observed.Replaced
	if !complete {
		result.Gone = observed.Gone
		result.DeletionEvidence = podsWindowDeletedFile + " is incomplete or does not continue the start listing's resourceVersion"
		if record.Error != "" {
			result.DeletionEvidence += ": " + record.Error
		}
		return result
	}
	if len(supplemented) > 0 {
		result.DeletionEvidence = fmt.Sprintf("%s supplies matching-UID DELETED events in the window for %s", podsWindowDeletedFile, strings.Join(supplemented, ", "))
	} else {
		result.DeletionEvidence = podsWindowDeletedFile + " supplies no matching-UID terminal event in the window for the missing pods"
	}
	return result
}
