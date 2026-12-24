<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Command natsmem measures what each holder of nats-server's memory costs on a JetStream cluster
// of three servers, for the hub's memory formula (hubSizing in infra/gcp/clusteredhub.go): the idle
// server, one Nats-Msg-Id in a stream's duplicate map, the meta group and one stream's and one idle
// bucket's Raft group, one entry of the subject index, one durable consumer, one idle bucket, the
// block cache's peak in a read of a whole stream, and a backup's peak on the stream's leader. It
// writes one JSON result (Result), which is committed as infra/gcp/testdata/natsmem-<date>.json.
//
// It runs on a cluster of its own, three nats-server processes of production's version, never on
// production's: it refuses a cluster that holds any stream when it starts, and it deletes every
// stream and bucket it made when it ends. It reads each server through its monitoring endpoint
// (/varz, /jsz) and, where the server's profiling port is open, its heap profile
// (/debug/pprof/heap), which every cost but the idle memory is read from; without one, every cost
// is a rise of /varz mem. The counts, sizes and rate are read on the day of the run and given as
// flags; with $rate ten times ENVOY_NOTIFICATIONS' busiest hour, for example:
//
//	natsmem -nats nats://n1:4222,nats://n2:4222,nats://n3:4222 \
//	  -monitor http://n1:8222,http://n2:8222,http://n3:8222 \
//	  -profile http://n1:6060,http://n2:6060,http://n3:6060 \
//	  -per-id-count 2064165 -message-bytes 1670 -raft-rate "$rate" \
//	  -subject-counts 1600000,1628350 -subject-length 200 -subject-length-from ENVOY_CI_REVISIONS \
//	  -out natsmem-2026-12-10.json
//
// natsmem -h lists every flag.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run parses args, runs the rig and writes its result, and returns the process's exit status: 2
// for flags it cannot run with, 1 for a run that failed, 0 otherwise. A run whose measurement
// finished but whose deletes failed still writes its result, and exits 1.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, out, err := parseFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err == nil {
		err = cfg.validate()
	}
	if err != nil {
		fmt.Fprintf(stderr, "natsmem: %v\n", err)
		return 2
	}
	result, err := Run(ctx, cfg)
	if result.ServerVersion != "" {
		err = errors.Join(err, writeResult(result, out, stdout))
	}
	if err != nil {
		fmt.Fprintf(stderr, "natsmem: %v\n", err)
		return 1
	}
	return 0
}

// parseFlags reads the run's Config and the result's file ("" for stdout) from args.
func parseFlags(args []string, stderr io.Writer) (Config, string, error) {
	flags := flag.NewFlagSet("natsmem", flag.ContinueOnError)
	flags.SetOutput(stderr)
	natsURL := flags.String("nats", "", "the cluster's client URLs, comma-separated")
	monitors := flags.String("monitor", "", "each server's monitoring endpoint (http_port), comma-separated")
	profiles := flags.String("profile", "", "each server's profiling endpoint (prof_port), comma-separated in -monitor's order; none reads /varz mem alone")
	out := flags.String("out", "", "the file the JSON result is written to; standard output when empty")
	prefix := flags.String("prefix", "NATSMEM", "the start of every stream's and bucket's name")
	replicas := flags.Int("replicas", 3, "the copies of every stream, bucket and consumer")
	perIDCount := flags.Int("per-id-count", 0, "the first duplicate-map fill's messages: the notification stream's 7-day maximum on the day of the run")
	perIDScale := flags.Int("per-id-scale", 10, "the second duplicate-map fill's multiple of -per-id-count")
	messageBytes := flags.Int("message-bytes", 0, "each duplicate-map and Raft message's payload: the notification stream's mean message size on the day of the run")
	idBytes := flags.Int("id-bytes", 36, "each Nats-Msg-Id's length")
	window := flags.Duration("window", 72*time.Hour, "the duplicate-map stream's age and duplicate window")
	raftStreams := flags.Int("raft-streams", 3, "the stream groups written at once in the Raft read")
	raftRate := flags.Float64("raft-rate", 0, "each written stream's publishes a second: ten times ENVOY_NOTIFICATIONS' busiest hour on the day of the run")
	raftFor := flags.Duration("raft-for", time.Minute, "how long the Raft read's writes run before it reads")
	consumers := flags.String("consumers", "1000,10000", "the durable consumer counts, comma-separated, each on a stream of its own")
	buckets := flags.Int("buckets", 100, "the idle buckets of the bucket read")
	subjectCounts := flags.String("subject-counts", "", "the subject-index fills' counts, comma-separated: the delivery stream's count limit and ten times the largest production subject count")
	subjectShape := flags.String("subject-shape", "intake-delivery", "the subject-index fills' subject form: intake-delivery or notification-agent")
	subjectLength := flags.Int("subject-length", 0, "every subject-index subject's length: the longest subject of any declared store (0 for the form's shortest)")
	subjectLengthFrom := flags.String("subject-length-from", "", "the declared store whose longest subject sets -subject-length")
	subjectPayload := flags.Int("subject-payload-bytes", 128, "each subject-index message's payload")
	settle := flags.Duration("settle", 15*time.Second, "the wait after each fill and before each whole-stream read: past nats-server's 10-second block cache expiry")
	sampleEvery := flags.Duration("sample-every", time.Second, "the interval of the reads during a whole-stream read and the backup")
	concurrency := flags.Int("concurrency", 16, "the consumer, bucket and delete calls run at once")
	publishWindow := flags.Int("publish-window", 1024, "the publishes of one writer waiting for their acknowledgement at once")
	if err := flags.Parse(args); err != nil {
		return Config{}, "", err
	}
	if flags.NArg() > 0 {
		return Config{}, "", fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	monitorURLs, profileURLs := list(*monitors), list(*profiles)
	if len(profileURLs) > 0 && len(profileURLs) != len(monitorURLs) {
		return Config{}, "", fmt.Errorf("-profile names %d endpoints and -monitor %d: give one of each for every server", len(profileURLs), len(monitorURLs))
	}
	servers := make([]ServerConfig, len(monitorURLs))
	for i, monitor := range monitorURLs {
		servers[i].MonitorURL = monitor
		if len(profileURLs) > 0 {
			servers[i].ProfileURL = profileURLs[i]
		}
	}
	consumerCounts, err := counts("-consumers", *consumers)
	if err != nil {
		return Config{}, "", err
	}
	fillCounts, err := counts("-subject-counts", *subjectCounts)
	if err != nil {
		return Config{}, "", err
	}
	shape, ok := shapes[*subjectShape]
	if !ok {
		return Config{}, "", fmt.Errorf("-subject-shape %q is neither intake-delivery nor notification-agent", *subjectShape)
	}
	fills := make([]SubjectIndexConfig, len(fillCounts))
	for i, count := range fillCounts {
		fills[i] = SubjectIndexConfig{
			Name:       fmt.Sprintf("%s_%d", *subjectShape, count),
			Shape:      shape,
			Count:      count,
			Length:     *subjectLength,
			LengthFrom: *subjectLengthFrom,
		}
	}
	return Config{
		NATSURL:  *natsURL,
		Servers:  servers,
		Prefix:   *prefix,
		Replicas: *replicas,
		PerID: PerIDConfig{
			Count:        *perIDCount,
			Scale:        *perIDScale,
			MessageBytes: *messageBytes,
			IDBytes:      *idBytes,
			Window:       *window,
		},
		Raft:                RaftConfig{Streams: *raftStreams, Rate: *raftRate, For: *raftFor},
		Consumers:           consumerCounts,
		Buckets:             *buckets,
		SubjectIndex:        fills,
		SubjectPayloadBytes: *subjectPayload,
		Settle:              *settle,
		SampleEvery:         *sampleEvery,
		Concurrency:         *concurrency,
		PublishWindow:       *publishWindow,
	}, *out, nil
}

// list is the comma-separated items of s, each trimmed, the empty ones left out.
func list(s string) []string {
	var items []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// counts is the comma-separated counts of the flag name's value s.
func counts(name, s string) ([]int, error) {
	var values []int
	for _, item := range list(s) {
		value, err := strconv.Atoi(item)
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", name, item, err)
		}
		values = append(values, value)
	}
	return values, nil
}

// writeResult writes result as indented JSON to the file out, or to stdout where out is "".
func writeResult(result Result, out string, stdout io.Writer) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the result: %w", err)
	}
	data = append(data, '\n')
	if out == "" {
		if _, err := stdout.Write(data); err != nil {
			return fmt.Errorf("write the result: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		return fmt.Errorf("write the result: %w", err)
	}
	return nil
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
// Command natsmem measures what each holder of nats-server's memory costs on a JetStream cluster
// of three servers, for the hub's memory formula (hubSizing in infra/gcp/clusteredhub.go): the idle
// server, one Nats-Msg-Id in a stream's duplicate map, the meta group and one stream's and one idle
// bucket's Raft group, one entry of the subject index, one durable consumer, one idle bucket, the
// block cache's peak in a read of a whole stream, and a backup's peak on the stream's leader. It
// writes one JSON result (Result), which is committed as infra/gcp/testdata/natsmem-<date>.json.
//
// It runs on a cluster of its own, three nats-server processes of production's version, never on
// production's: it refuses a cluster that holds any stream when it starts, and it deletes every
// stream and bucket it made when it ends. It reads each server through its monitoring endpoint
// (/varz, /jsz) and its heap profile (/debug/pprof/heap). Exactly three distinct client, monitor
// and profile endpoints are required, with client/monitor identities matched and every server
// reporting 2.15.3. Profile identity is an operator-supplied slot binding, not an observed name.
// The counts, sizes and rate are read on the day of the run and given as flags; for example:
//
//	natsmem -nats nats://n1:4222,nats://n2:4222,nats://n3:4222 \
//	  -monitor http://n1:8222,http://n2:8222,http://n3:8222 \
//	  -profile http://n1:6060,http://n2:6060,http://n3:6060 \
//	  -per-id-count 2064165 -message-bytes 1670 -raft-rate "$rate" \
//	  -subject-counts 1600000,1628350 -subject-length 200 -subject-length-from ENVOY_CI_REVISIONS \
//	  -out natsmem-2026-12-10.json -- envoy-infra store backup [backup flags]
//
// The holder run requires backup argv and never writes it into the public result. It first runs
// that command on empty declared BackedUp stores, then deletes those stores before measuring.
// Generate a dedicated cluster's static authorization with -write-backup-user <dir>; include the
// resulting auth.conf in the servers' configuration and pass backup.seed to the backup command.
// Quiescence requires exact stream/group cleanup, bounded residuals against idle, and two forced-GC
// samples at least -settle apart. A stale unforced peak runs the operation again with gc=1 samples
// at -forced-sample-every. Each result retains the controls, both runs and an idle noise window.
// -phase-file appends and syncs timestamps for an external process/cgroup high-water observer.
// -reset-file replaces the servers with fresh ones after each experiment's deletes, through a file
// handshake with the process that runs them: the rig writes the next sequence number to
// <reset-file>.req, and waits for that process to write it to <reset-file>.ack.<i> for each server
// i in -monitor's order. The retention each delete left is recorded, and the fresh servers must
// read idle before the next experiment.
// -mixture selects the reviewed source-form experiment instead, with no backup command needed.
// The exact file digest must match -mixture-review-sha256, its status must be complete, and its
// boundary list empty. The result records the proposed two-window schedule and the input echo.
//
// natsmem -h lists every flag.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run parses args, runs the rig and writes its result, and returns the process's exit status: 2
// for flags it cannot run with, 1 for a run that failed, 0 otherwise. A run whose measurement
// finished but whose deletes failed still writes its result, and exits 1.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, out, err := parseFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err == nil && cfg.WriteBackupUser != "" {
		if err := writeBackupUser(cfg.WriteBackupUser); err != nil {
			fmt.Fprintf(stderr, "natsmem: write backup user: %v\n", err)
			return 1
		}
		return 0
	}
	cfg.defaults()
	if err == nil {
		err = cfg.validate()
	}
	if err != nil {
		fmt.Fprintf(stderr, "natsmem: %v\n", err)
		return 2
	}
	result, err := Run(ctx, cfg)
	if result.ServerVersion != "" {
		err = errors.Join(err, writeResult(result, out, stdout))
	}
	if err != nil {
		fmt.Fprintf(stderr, "natsmem: %v\n", err)
		return 1
	}
	return 0
}

// parseFlags reads the run's Config and the result's file ("" for stdout) from args.
func parseFlags(args []string, stderr io.Writer) (Config, string, error) {
	flags := flag.NewFlagSet("natsmem", flag.ContinueOnError)
	flags.SetOutput(stderr)
	natsURL := flags.String("nats", "", "the cluster's client URLs, comma-separated")
	monitors := flags.String("monitor", "", "each server's monitoring endpoint (http_port), comma-separated")
	profiles := flags.String("profile", "", "three distinct profiling endpoints, comma-separated in -monitor/-nats slot order; binding is operator-supplied")
	out := flags.String("out", "", "the file the JSON result is written to; standard output when empty")
	prefix := flags.String("prefix", "NATSMEM", "the start of synthetic stream and bucket names (backup stores keep their declared names)")
	replicas := flags.Int("replicas", 3, "the copies of every stream, bucket and consumer")
	perIDCount := flags.Int("per-id-count", 0, "the first duplicate-map fill's messages: the notification stream's 7-day maximum on the day of the run")
	perIDScale := flags.Int("per-id-scale", 10, "the second duplicate-map fill's multiple of -per-id-count")
	messageBytes := flags.Int("message-bytes", 0, "each duplicate-map and Raft message's payload: the notification stream's mean message size on the day of the run")
	idBytes := flags.Int("id-bytes", 36, "each Nats-Msg-Id's length")
	window := flags.Duration("window", 72*time.Hour, "the duplicate-map stream's age and duplicate window")
	mixture := flags.String("mixture", "", "the reviewed natsmem-mixture/v1 synthetic source-form input; selects the continuous two-window experiment")
	reviewDigest := flags.String("mixture-review-sha256", "", "SHA-256 of the exact mixture file approved by the caller's gap review; required with -mixture")
	revision := flags.String("rig-revision", "", "the rig's full git revision, if the build did not stamp one")
	raftStreams := flags.Int("raft-streams", 3, "the stream groups written at once in the Raft read")
	raftRate := flags.Float64("raft-rate", 0, "each written stream's publishes a second: ten times ENVOY_NOTIFICATIONS' busiest hour on the day of the run")
	raftFor := flags.Duration("raft-for", time.Minute, "how long the Raft read's writes run before it reads")
	consumers := flags.String("consumers", "1000,10000", "the durable consumer counts, comma-separated, each on a stream of its own")
	buckets := flags.Int("buckets", 100, "the idle buckets of the bucket read")
	subjectCounts := flags.String("subject-counts", "", "the subject-index fills' counts, comma-separated: the delivery stream's count limit and ten times the largest production subject count")
	subjectShape := flags.String("subject-shape", "intake-delivery", "the subject-index fills' subject form: intake-delivery or notification-agent")
	subjectLength := flags.Int("subject-length", 0, "every subject-index subject's length: the longest subject of any declared store (0 for the form's shortest)")
	subjectLengthFrom := flags.String("subject-length-from", "", "the declared store whose longest subject sets -subject-length")
	subjectPayload := flags.Int("subject-payload-bytes", 128, "each subject-index message's payload")
	settle := flags.Duration("settle", 15*time.Second, "the wait after each fill and before each whole-stream read: past nats-server's 10-second block cache expiry")
	sampleEvery := flags.Duration("sample-every", time.Second, "the interval of the reads during a whole-stream read and the backup")
	concurrency := flags.Int("concurrency", 16, "the consumer, bucket and delete calls run at once")
	publishWindow := flags.Int("publish-window", 1024, "the publishes of one writer waiting for their acknowledgement at once")
	forcedSampleEvery := flags.Duration("forced-sample-every", 10*time.Second, "the forced-GC second run's sample interval")
	quiesceTimeout := flags.Duration("quiesce-timeout", 5*time.Minute, "refuse if a baseline or post-delete control is not quiet within this bound")
	epsilonBytes := flags.Int64("epsilon-bytes", 1<<20, "maximum per-server live-heap and Raft change between quiet readings, and idle sampler noise")
	residualBytes := flags.Int64("residual-bytes", 8<<20, "maximum per-server post-delete memory residual against idle")
	raftToleranceBytes := flags.Int64("raft-tolerance-bytes", 1<<20, "maximum Raft residual above idle plus expected streams' own groups")
	nullFor := flags.Duration("null-for", 0, "idle sampler-noise window (0 uses at least settle, two samples and one forced sample)")
	phaseFile := flags.String("phase-file", "", "append and sync timestamped phase boundaries to this private file")
	writeUser := flags.String("write-backup-user", "", "write fresh backup.seed (0600) and auth.conf into this directory, then exit")
	resetFile := flags.String("reset-file", "", "replace the servers with fresh ones after each experiment through <path>.req and <path>.ack.<i> (empty: the same servers must return to idle)")
	if err := flags.Parse(args); err != nil {
		return Config{}, "", err
	}
	backupCmd := append([]string(nil), flags.Args()...)
	monitorURLs, profileURLs := list(*monitors), list(*profiles)
	if len(profileURLs) > 0 && len(profileURLs) != len(monitorURLs) {
		return Config{}, "", fmt.Errorf("-profile names %d endpoints and -monitor %d: give one of each for every server", len(profileURLs), len(monitorURLs))
	}
	servers := make([]ServerConfig, len(monitorURLs))
	for i, monitor := range monitorURLs {
		servers[i].MonitorURL = monitor
		if len(profileURLs) > 0 {
			servers[i].ProfileURL = profileURLs[i]
		}
	}
	consumerCounts, err := counts("-consumers", *consumers)
	if err != nil {
		return Config{}, "", err
	}
	fillCounts, err := counts("-subject-counts", *subjectCounts)
	if err != nil {
		return Config{}, "", err
	}
	shape, ok := shapes[*subjectShape]
	if !ok {
		return Config{}, "", fmt.Errorf("-subject-shape %q is neither intake-delivery nor notification-agent", *subjectShape)
	}
	fills := make([]SubjectIndexConfig, len(fillCounts))
	for i, count := range fillCounts {
		fills[i] = SubjectIndexConfig{
			Name:       fmt.Sprintf("%s_%d", *subjectShape, count),
			Shape:      shape,
			Count:      count,
			Length:     *subjectLength,
			LengthFrom: *subjectLengthFrom,
		}
	}
	return Config{
		NATSURL:             *natsURL,
		Servers:             servers,
		Prefix:              *prefix,
		Replicas:            *replicas,
		MixtureFile:         *mixture,
		MixtureReviewSHA256: *reviewDigest,
		RigRevision:         *revision,
		PerID: PerIDConfig{
			Count:        *perIDCount,
			Scale:        *perIDScale,
			MessageBytes: *messageBytes,
			IDBytes:      *idBytes,
			Window:       *window,
		},
		Raft:                RaftConfig{Streams: *raftStreams, Rate: *raftRate, For: *raftFor},
		Consumers:           consumerCounts,
		Buckets:             *buckets,
		SubjectIndex:        fills,
		SubjectPayloadBytes: *subjectPayload,
		Settle:              *settle,
		SampleEvery:         *sampleEvery,
		Concurrency:         *concurrency,
		PublishWindow:       *publishWindow,
		BackupCmd:           backupCmd,
		ForcedSampleEvery:   *forcedSampleEvery,
		QuiesceTimeout:      *quiesceTimeout,
		EpsilonBytes:        *epsilonBytes,
		ResidualBytes:       *residualBytes,
		RaftToleranceBytes:  *raftToleranceBytes,
		NullFor:             *nullFor,
		PhaseFile:           *phaseFile,
		WriteBackupUser:     *writeUser,
		ResetFile:           *resetFile,
	}, *out, nil
}

// list is the comma-separated items of s, each trimmed, the empty ones left out.
func list(s string) []string {
	var items []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// counts is the comma-separated counts of the flag name's value s.
func counts(name, s string) ([]int, error) {
	var values []int
	for _, item := range list(s) {
		value, err := strconv.Atoi(item)
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", name, item, err)
		}
		values = append(values, value)
	}
	return values, nil
}

// writeResult writes result as indented JSON to the file out, or to stdout where out is "".
func writeResult(result Result, out string, stdout io.Writer) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the result: %w", err)
	}
	data = append(data, '\n')
	if out == "" {
		if _, err := stdout.Write(data); err != nil {
			return fmt.Errorf("write the result: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		return fmt.Errorf("write the result: %w", err)
	}
	return nil
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
