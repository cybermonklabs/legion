package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const podsWindowDeletedFile = "pods-window-deleted.json"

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

// A missing container status or a counter that moved backwards cannot establish zero restarts.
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

// Only a watch continued from the exact start listing can establish the terminal status of a pod
// that is no longer listed. Partial watches may prove a positive restart but cannot prove zero.
func restartsWithDeletedPods(step string, start, end kubePodList, ws, we time.Time) podRestarts {
	observed := podRestartsOf(start, end)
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
	}
	result := podRestartsOf(start, augmented)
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
