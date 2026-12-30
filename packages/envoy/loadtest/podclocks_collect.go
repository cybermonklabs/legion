package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

type podClockKubeState struct {
	Running *struct {
		StartedAt time.Time `json:"startedAt"`
	} `json:"running"`
	Terminated *struct {
		ContainerID string    `json:"containerID"`
		StartedAt   time.Time `json:"startedAt"`
	} `json:"terminated"`
}

type podClockKubePod struct {
	Metadata struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		UID       string `json:"uid"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Name string `json:"name"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		ContainerStatuses []struct {
			Name         string            `json:"name"`
			ContainerID  string            `json:"containerID"`
			RestartCount int               `json:"restartCount"`
			State        podClockKubeState `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func (p podClockKubePod) dispatch() bool {
	return slices.ContainsFunc(p.Spec.Containers, func(c struct {
		Name string `json:"name"`
	}) bool {
		return c.Name == cgroupDispatchContainer
	})
}

func (p podClockKubePod) identities() []podClockIdentity {
	var ids []podClockIdentity
	for _, c := range p.Status.ContainerStatuses {
		if c.Name != cgroupDispatchContainer {
			continue
		}
		id := podClockIdentity{Namespace: p.Metadata.Namespace, Pod: p.Metadata.Name, UID: p.Metadata.UID, ContainerID: c.ContainerID, RestartCount: c.RestartCount}
		switch {
		case c.State.Running != nil:
			id.StartedAt = c.State.Running.StartedAt
		case c.State.Terminated != nil:
			id.ContainerID, id.StartedAt = c.State.Terminated.ContainerID, c.State.Terminated.StartedAt
		}
		ids = append(ids, id)
	}
	return ids
}

type podClockCensus struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []podClockKubePod `json:"items"`
}

type podClockWatchEvent struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

type podClockObserver struct {
	namespace string
	selector  string
	out       string
	readPG    func(context.Context) (time.Time, error)
	record    podClockRecord
	known     map[podClockIdentity]int
}

func podClockKubectl(ctx context.Context, namespace string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"-n", namespace}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubectl %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (o *podClockObserver) save() error { return writeIndentedJSON(o.out, o.record) }

func (o *podClockObserver) census(ctx context.Context) (podClockCensus, error) {
	var census podClockCensus
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := podClockKubectl(readCtx, o.namespace, "get", "pods", "-l", o.selector, "-o", "json")
	if err != nil {
		return census, err
	}
	if err := json.Unmarshal(raw, &census); err != nil {
		return census, fmt.Errorf("decode pod census: %w", err)
	}
	if census.Metadata.ResourceVersion == "" {
		return census, errors.New("pod census has no resourceVersion")
	}
	return census, nil
}

func (o *podClockObserver) readPod(ctx context.Context, id podClockIdentity) (time.Time, error) {
	raw, err := podClockKubectl(ctx, o.namespace, "exec", id.Pod, "-c", cgroupDispatchContainer, "--", "date", "-u", "+%s.%N")
	if err != nil {
		return time.Time{}, err
	}
	seconds, nanos, found := strings.Cut(strings.TrimSpace(string(raw)), ".")
	if !found || len(nanos) != 9 {
		return time.Time{}, fmt.Errorf("pod date is not seconds.nanoseconds: %q", strings.TrimSpace(string(raw)))
	}
	s, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	ns, err := strconv.ParseInt(nanos, 10, 64)
	if err != nil || ns < 0 || ns >= int64(time.Second) {
		return time.Time{}, fmt.Errorf("pod date has invalid nanoseconds %q", nanos)
	}
	return time.Unix(s, ns).UTC(), nil
}

func (o *podClockObserver) verify(ctx context.Context, id podClockIdentity) (podClockIdentity, error) {
	raw, err := podClockKubectl(ctx, o.namespace, "get", "pod", id.Pod, "-o", "json")
	if err != nil {
		return podClockIdentity{}, err
	}
	var pod podClockKubePod
	if err := json.Unmarshal(raw, &pod); err != nil {
		return podClockIdentity{}, err
	}
	ids := pod.identities()
	if len(ids) != 1 {
		return podClockIdentity{}, errors.New("Dispatch container identity is absent")
	}
	return ids[0], nil
}

func (o *podClockObserver) sample(ctx context.Context, id podClockIdentity, phase string) error {
	index, exists := o.known[id]
	if !exists {
		index = len(o.record.Pods)
		o.known[id] = index
		o.record.Pods = append(o.record.Pods, podClockPod{Identity: id})
	}
	for range pgClockReads {
		readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		sample := takePodClockSample(readCtx, phase, id, o.readPG, o.readPod, o.verify)
		cancel()
		o.record.Pods[index].Samples = append(o.record.Pods[index].Samples, sample)
		if err := o.save(); err != nil {
			return err
		}
		if sample.Error != "" || ctx.Err() != nil {
			break
		}
	}
	return nil
}

func (o *podClockObserver) observe(ctx context.Context, pod podClockKubePod, phase string) error {
	if !pod.dispatch() {
		return nil
	}
	ids := pod.identities()
	if phase == "discovered" {
		ids = slices.DeleteFunc(ids, func(id podClockIdentity) bool { return !id.valid() })
	}
	if len(ids) == 0 {
		if phase != "discovered" {
			o.record.Errors = append(o.record.Errors, fmt.Sprintf("%s/%s has no Dispatch container status at %s", pod.Metadata.Namespace, pod.Metadata.Name, phase))
		}
		return nil
	}
	for _, id := range ids {
		_, known := o.known[id]
		if phase != "start" && !known {
			previousCount := -1
			for previous := range o.known {
				if previous.Namespace == id.Namespace && previous.Pod == id.Pod && previous.UID == id.UID {
					previousCount = max(previousCount, previous.RestartCount)
				}
			}
			if id.RestartCount > previousCount+1 {
				o.record.Errors = append(o.record.Errors, fmt.Sprintf("%s/%s skipped restart identities between %d and %d", id.Namespace, id.Pod, previousCount, id.RestartCount))
			}
		}
		switch phase {
		case "start":
			o.record.Start = append(o.record.Start, id)
		case "end":
			if !known {
				o.record.Observed = append(o.record.Observed, id)
				if err := o.sample(ctx, id, "discovered"); err != nil {
					return err
				}
			}
			o.record.End = append(o.record.End, id)
		case "discovered":
			if known {
				continue
			}
			o.record.Observed = append(o.record.Observed, id)
		}
		if err := o.sample(ctx, id, phase); err != nil {
			return err
		}
	}
	return nil
}

func collectPodClocks(ctx context.Context, o *podClockObserver, ready, stop string) error {
	start, err := o.census(ctx)
	if err != nil {
		o.record.Errors = append(o.record.Errors, "initial census: "+err.Error())
		return o.save()
	}
	o.record.StartResourceVersion = start.Metadata.ResourceVersion
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	watch := exec.CommandContext(watchCtx, "kubectl", "-n", o.namespace, "get", "pods", "-l", o.selector, "--watch-only", "--output-watch-events", "--resource-version="+start.Metadata.ResourceVersion, "--request-timeout=0", "-o", "json")
	stdout, err := watch.StdoutPipe()
	if err != nil {
		return err
	}
	var watchErr bytes.Buffer
	watch.Stderr = &watchErr
	if err := watch.Start(); err != nil {
		o.record.Errors = append(o.record.Errors, "start pod watch: "+err.Error())
		return o.save()
	}
	events := make(chan podClockWatchEvent, 64)
	eventQueue := events
	streamClosed := make(chan struct{})
	type watchResult struct{ decode, wait error }
	watchDone := make(chan watchResult, 1)
	go func() {
		dec := json.NewDecoder(stdout)
		var decodeErr error
		for {
			var event podClockWatchEvent
			if decodeErr = dec.Decode(&event); decodeErr != nil {
				break
			}
			events <- event
		}
		close(streamClosed)
		close(events)
		watchDone <- watchResult{decode: decodeErr, wait: watch.Wait()}
	}()
	joined := false
	defer func() {
		if !joined {
			cancelWatch()
			for range eventQueue {
			}
			<-watchDone
		}
	}()
	for _, pod := range start.Items {
		if err := o.observe(ctx, pod, "start"); err != nil {
			return err
		}
	}
	if err := o.save(); err != nil {
		return err
	}
	if err := os.WriteFile(ready, []byte("ready\n"), 0o600); err != nil {
		return err
	}
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	failed := false
	stopping := false
	for !stopping {
		select {
		case <-ctx.Done():
			o.record.Errors = append(o.record.Errors, "clock observer interrupted before its end census")
			stopping = true
		case event, ok := <-events:
			if !ok {
				failed = true
				events = nil
				continue
			}
			switch event.Type {
			case "BOOKMARK":
			case "ADDED", "MODIFIED", "DELETED":
				var pod podClockKubePod
				if err := json.Unmarshal(event.Object, &pod); err != nil {
					o.record.Errors = append(o.record.Errors, "decode watch pod: "+err.Error())
					failed = true
					continue
				}
				if err := o.observe(ctx, pod, "discovered"); err != nil {
					return err
				}
			default:
				failed = true
				o.record.Errors = append(o.record.Errors, "pod watch event "+event.Type)
			}
		case <-poll.C:
			if _, err := os.Stat(stop); err == nil {
				stopping = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	end, endErr := o.census(ctx)
	if endErr != nil {
		o.record.Errors = append(o.record.Errors, "final census: "+endErr.Error())
	} else {
		o.record.EndResourceVersion = end.Metadata.ResourceVersion
		for _, pod := range end.Items {
			if err := o.observe(ctx, pod, "end"); err != nil {
				return err
			}
		}
	}
	select {
	case <-streamClosed:
		failed = true
		o.record.Errors = append(o.record.Errors, "pod watch ended before the final census completed")
	default:
	}
	cancelWatch()
	for event := range eventQueue {
		if event.Type == "BOOKMARK" {
			continue
		}
		if event.Type != "ADDED" && event.Type != "MODIFIED" && event.Type != "DELETED" {
			failed = true
			continue
		}
		var pod podClockKubePod
		if err := json.Unmarshal(event.Object, &pod); err != nil {
			failed = true
			continue
		}
		if err := o.observe(ctx, pod, "discovered"); err != nil {
			return err
		}
	}
	result := <-watchDone
	joined = true
	if result.decode != nil && !errors.Is(result.decode, io.EOF) && !errors.Is(result.decode, context.Canceled) {
		failed = true
	}
	if watchErr.Len() > 0 {
		o.record.Errors = append(o.record.Errors, "pod watch: "+strings.TrimSpace(watchErr.String()))
		failed = true
	}
	// A List cannot recover short-lived containers omitted by a broken watch.
	o.record.WatchComplete = !failed && endErr == nil && ctx.Err() == nil
	return o.save()
}

func runPodClocks(args []string) error {
	fs := newCommandFlagSet("pod-clocks", "-namespace <copy> -selector <run label> -pg-file <path> -out <json> -ready <path> -stop <path>",
		"Brackets each Dispatch container's date with Postgres clock_timestamp reads, before and after the window and on watch-discovered identities. Keeps every raw attempt and identity verification; incomplete coverage cannot establish a shared-burst pass.")
	namespace := fs.String("namespace", "", "isolated copy namespace (required)")
	selector := fs.String("selector", "", "label selector of the isolated run (required)")
	pgFile := fs.String("pg-file", "", "private file holding the copy's direct Postgres URL (required)")
	out := fs.String("out", "", "raw per-container clock evidence JSON file (required)")
	ready := fs.String("ready", "", "created after the initial census and clock probes finish (required)")
	stop := fs.String("stop", "", "appearance requests the final census and clock probes (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *namespace == "" || *selector == "" || *pgFile == "" || *out == "" || *ready == "" || *stop == "" {
		return errors.New("-namespace, -selector, -pg-file, -out, -ready and -stop are required")
	}
	pg := ""
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	if _, ok := parsePG(pg); !ok {
		return errors.New("-pg-file does not hold a Postgres URL")
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o700); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	o := podClockObserver{namespace: *namespace, selector: *selector, out: *out, known: map[podClockIdentity]int{}, record: podClockRecord{Schema: 1, Namespace: *namespace}}
	connectCtx, connectCancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := pgx.Connect(connectCtx, pg)
	connectCancel()
	if err != nil {
		// The record reaches the report; the cause, which can name the copy's host, stays in the observer's log.
		fmt.Fprintln(os.Stderr, "pod-clocks: connect to copy database:", err)
		o.record.Errors = append(o.record.Errors, "connect to copy database failed")
		return o.save()
	}
	defer conn.Close(context.Background())
	o.readPG = func(ctx context.Context) (time.Time, error) { return readPGClockTime(ctx, conn) }
	return collectPodClocks(ctx, &o, *ready, *stop)
}
