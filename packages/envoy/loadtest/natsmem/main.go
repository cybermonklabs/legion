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

func parseFlags(args []string, stderr io.Writer) (Config, string, error) {
	flags := flag.NewFlagSet("natsmem", flag.ContinueOnError)
	flags.SetOutput(stderr)
	natsURL := flags.String("nats", "", "the cluster's client URLs, comma-separated")
	monitors := flags.String("monitor", "", "each server's monitoring endpoint (http_port), comma-separated")
	profiles := flags.String("profile", "", "each server's profiling endpoint (prof_port), comma-separated in -monitor's order; none reads /varz mem alone")
	server := flags.String("server", "", "a nats-server binary: the rig starts three servers of it on loopback, reads each one's /varz and heap profile, and stops them at its end; give no -nats, -monitor or -profile with it")
	serverDir := flags.String("server-dir", "", "the directory under which -server's servers store, each run in a new directory it removes at its end; empty for the system's temporary directory")
	stepList := flags.String("steps", strings.Join(steps, ","), "the steps to run after the idle read, comma-separated: "+strings.Join(steps, ", "))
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
		NATSURL:      *natsURL,
		Servers:      servers,
		ServerBinary: *server,
		ServerDir:    *serverDir,
		Steps:        list(*stepList),
		Prefix:       *prefix,
		Replicas:     *replicas,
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

func list(s string) []string {
	var items []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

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
