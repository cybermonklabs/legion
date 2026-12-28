package envoyload

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func validateDropBuild(tags []string, flags map[string]string, ldflags []string, every int) error {
	if !slices.Contains(tags, dropBuildTag) || slices.Contains(tags, faultBuildTag) {
		return fmt.Errorf("drop_after_storage needs a listener build with tags: [%s], without %s", dropBuildTag, faultBuildTag)
	}
	for _, flag := range ldflags {
		if strings.Contains(flag, "harnessDropEveryBuild") {
			return errors.New("drop_after_storage: configure harnessDropEveryBuild through flags, not ldflags")
		}
	}
	period := "100"
	if value, exists := flags["harnessDropEveryBuild"]; exists {
		period = value
	}
	for _, digit := range period {
		if digit < '0' || digit > '9' {
			return fmt.Errorf("drop_after_storage: harnessDropEveryBuild=%q is not a positive decimal integer", period)
		}
	}
	n, err := strconv.ParseUint(period, 10, 64)
	if err != nil || n == 0 || n != uint64(every) {
		return fmt.Errorf("drop_after_storage: harnessDropEveryBuild=%q must equal every=%d", period, every)
	}
	return nil
}

type dropProcess struct {
	InstanceID string      `json:"instance_id"`
	MachineID  string      `json:"machine_id"`
	PID        int         `json:"pid"`
	StartedAt  time.Time   `json:"started_at"`
	Build      BuildResult `json:"build"`
}

func (w *loadWorkload) dropBuild(every int) (any, error) {
	run := w.oc.Run
	if len(run.Phases) != 1 || len(run.Phases[0].Profiles) != 1 || len(run.Phases[0].Events) != 0 {
		return nil, errors.New("drop_after_storage: dedicated single-phase run permits no steps, moves or restarts")
	}
	w.oc.Recorder.mu.Lock()
	results := slices.Clone(w.oc.Recorder.builds)
	w.oc.Recorder.mu.Unlock()
	builds := []dropProcess{}
	for _, replica := range w.liveReplicas() {
		result, err := run.dropBuildOf(results, replica.InstanceID, every)
		if err != nil {
			return builds, err
		}
		w.programMu.RLock()
		child := w.children[replica.InstanceID]
		w.programMu.RUnlock()
		if child == nil {
			return builds, fmt.Errorf("drop_after_storage: listener %s has no process spool", replica.InstanceID)
		}
		output := child.Output()
		if output.PID == nil || *output.PID <= 0 || output.WaitResult != nil {
			return builds, fmt.Errorf("drop_after_storage: listener %s is not the same running process", replica.InstanceID)
		}
		builds = append(builds, dropProcess{InstanceID: replica.InstanceID, MachineID: replica.MachineID, PID: *output.PID, StartedAt: output.StartedAt, Build: result})
	}
	if len(builds) == 0 {
		return builds, errors.New("drop_after_storage: no live listener")
	}
	return builds, nil
}

func (run *EffectiveRun) dropBuildOf(results []BuildResult, listener string, every int) (BuildResult, error) {
	program, _, ok := run.generationOf(listener)
	if !ok || len(program.Generations) != 1 {
		return BuildResult{}, fmt.Errorf("drop_after_storage: listener %s must keep its one process generation", listener)
	}
	i := slices.IndexFunc(results, func(r BuildResult) bool { return r.Program == program.Program && r.Drive == "" })
	if i < 0 {
		return BuildResult{}, fmt.Errorf("drop_after_storage: listener %s has no recorded build", listener)
	}
	result := results[i]
	if err := validateDropBuild(result.Tags, result.Flags, result.LDFlags, every); err != nil {
		return BuildResult{}, err
	}
	if result.BinarySHA256 == nil {
		return BuildResult{}, errors.New("drop_after_storage: listener build records no binary SHA-256")
	}
	return result, nil
}

func (w *loadWorkload) dropStreamID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, faultMetricsBound)
	defer cancel()
	info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return "", fmt.Errorf("drop_after_storage: independent stream read: %w", err)
	}
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return "", errors.New("drop_after_storage: notification stream carries no incarnation metadata")
	}
	return id, nil
}

func (w *loadWorkload) readListenerDiscards(ctx context.Context) ([]StoredDiscard, error) {
	logs, err := w.programLogs(ctx, programListener)
	if err != nil {
		return nil, err
	}
	var records []StoredDiscard
	for _, log := range logs {
		program, _, found := w.generationOf(log.InstanceID)
		if !found {
			return records, fmt.Errorf("drop_after_storage: log %s names no listener generation", log.InstanceID)
		}
		attempts, err := parseStoredDiscards(log)
		if err != nil {
			return records, err
		}
		for _, attempt := range attempts {
			if attempt.MachineID != program.MachineID {
				return records, fmt.Errorf("drop_after_storage: listener %s logged machine %s, want %s", log.InstanceID, attempt.MachineID, program.MachineID)
			}
			records = append(records, attempt)
		}
	}
	return nonNilSlice(records), nil
}
