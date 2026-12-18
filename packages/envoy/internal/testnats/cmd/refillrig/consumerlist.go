package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// The two sets check-session-consumer-list.sh lays the stream's consumers out by: the live set,
// registered through the listener, whose consumers fill the first page of the list after the
// listener's own durable; and the stale set, whose consumers stand with no session record behind
// them, so the listener's sweep reads their sessions gone.
const (
	liveSet  = "live"
	staleSet = "stale"
)

// The cases check-session-consumer-list.sh runs, each with rules of its own (runListRules) and a
// judgement of its own (runListJudge).
const (
	caseMissingOnly = "missing-only"
	caseBoundary    = "boundary"
	caseRefusal     = "refusal"
)

// standinPosition is the list position boundary replaces with a stand-in: a live session's.
const standinPosition = 100

// consumerSnapshot is what snapshot writes: the stream's identity, every consumer the stream holds
// in name order (the server's own list order, nats-server v2.15.1 jsConsumerListRequest) with the
// floor a delete of it records, and the resume record of every session of the sets.
type consumerSnapshot struct {
	Taken           string              `json:"taken"`
	StreamID        string              `json:"stream_id"`
	ListenerDurable string              `json:"listener_durable"`
	Sets            []snapshotSet       `json:"sets"`
	Total           int                 `json:"total"`
	Positions       []listedPosition    `json:"positions"`
	Resume          []resumeObservation `json:"resume"`
}

type snapshotSet struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// listedPosition is one consumer at its position in the complete list. AckFloor is bus.AckFloor of
// its info, the floor a delete of it records (bus.SessionConsumers.Delete).
type listedPosition struct {
	Position      int       `json:"position"`
	Name          string    `json:"name"`
	AckFloor      uint64    `json:"ack_floor"`
	NumAckPending int       `json:"num_ack_pending"`
	Created       time.Time `json:"created"`
}

// resumeObservation is a session's resume record (bus.SessionResumeRecord) as the stream holds it.
type resumeObservation struct {
	Session  string `json:"session"`
	Floor    uint64 `json:"floor"`
	StreamID string `json:"stream_id"`
}

// runStale creates the consumer of every session of the sets, straight on the server and exactly
// as the listener creates one (bus.SessionConsumers.Ensure on the session's agent subject), and
// writes no session record, so the listener's session registry reads each of those sessions gone
// and its sweep deletes the consumer once it lists it. It first publishes -pad messages
// (publishPad), at least as many as the largest set has. Each consumer then starts at a sequence of
// its own inside the pad, the pad's first sequence plus one plus its index in its set, so each has
// a floor no other consumer of its set has (bus.AckFloor reads the sequence before the start of a
// consumer that delivered nothing), and none at the floor a consumer created before the pad was
// created at. The pad holds every such start: Ensure clamps a start past the sequence after the
// stream's last to the stream's first sequence.
func runStale(args []string) error {
	flags := flag.NewFlagSet("stale", flag.ContinueOnError)
	url := flags.String("nats", "", "the NATS server's own URL, not the proxy's")
	spec := flags.String("sets", "", "session sets, name=count,...")
	pad := flags.Int("pad", 0, "messages to publish on the stream before the consumers are created, at least the largest set's count")
	if err := flags.Parse(args); err != nil {
		return err
	}
	sets, err := parseSets(*spec)
	if err != nil {
		return err
	}
	for _, set := range sets {
		if set.count > *pad {
			return fmt.Errorf("-pad %d is below set %s's %d consumers: each starts inside the pad", *pad, set.name, set.count)
		}
	}
	// The pad and every create are bounded at 5 minutes together, far past the seconds they take,
	// so a server that stops answering ends the command rather than holding the script.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	padSubject, padFirst, err := publishPad(ctx, *url, *pad)
	if err != nil {
		return err
	}
	consumers, err := bus.ConnectSessionConsumers([]string{*url}, 0, nil)
	if err != nil {
		return err
	}
	defer consumers.Close()
	started := time.Now()
	created := 0
	for _, set := range sets {
		for index := range set.count {
			id := sessionID(set.name, index)
			start := padFirst + 1 + uint64(index)
			made, err := consumers.Ensure(ctx, id, []string{contracts.LegacyAgentSubject(id)}, start)
			if err != nil {
				return fmt.Errorf("create the consumer of %s: %w", id, err)
			}
			if !made.Created {
				return fmt.Errorf("the consumer of %s was there already: the stale set must be new", id)
			}
			created++
		}
	}
	fmt.Printf("published %d pad messages on %s and created %d session consumers in %s\n", *pad, padSubject, created, time.Since(started).Round(time.Millisecond))
	return nil
}

// publishPad publishes count messages on an agent subject no session of the sets has, straight on
// the server at url, and returns that subject and the stream sequence of the first message. Its
// connection is closed once it returns.
func publishPad(ctx context.Context, url string, count int) (string, uint64, error) {
	conn, js, err := connect(url)
	if err != nil {
		return "", 0, err
	}
	defer conn.Close()
	subject := contracts.LegacyAgentSubject(sessionID("pad", 0))
	var first uint64
	for index := range count {
		data, err := json.Marshal(contracts.Envelope{
			EventID:        fmt.Sprintf("refill-pad-%d", index),
			Source:         "refillrig",
			SourceEventID:  fmt.Sprintf("pad-%d", index),
			Topic:          subject,
			DedupeKey:      fmt.Sprintf("refill-pad-%d-%d", time.Now().UnixNano(), index),
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: "refillrig stream pad",
			Payload:        "{}",
			TraceID:        fmt.Sprintf("refill-pad-%d", index),
		})
		if err != nil {
			return "", 0, err
		}
		ack, err := js.Publish(subject, data, nats.Context(ctx))
		if err != nil {
			return "", 0, fmt.Errorf("publish pad %d on %s: %w", index, subject, err)
		}
		if index == 0 {
			first = ack.Sequence
		}
	}
	return subject, first, nil
}

// runSnapshot writes a consumerSnapshot of the server at -nats, read straight from it: the complete
// consumer list through nats.go's jetstream package, so the code under test reads none of it, and
// each session's resume record through the bus's stored-message read.
func runSnapshot(args []string) error {
	flags := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	url := flags.String("nats", "", "the NATS server's own URL, not the proxy's")
	out := flags.String("out", "", "file to write the snapshot to")
	spec := flags.String("sets", "", "session sets whose resume records to read, name=count,...")
	machine := flags.String("machine", machineID, "machine id the listener runs under, whose durable the snapshot names")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("no -out")
	}
	sets, err := parseSets(*spec)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client, err := bus.Connect([]string{*url}, bus.WithName("refillrig"))
	if err != nil {
		return err
	}
	defer client.Close()
	snapshot := consumerSnapshot{Taken: time.Now().UTC().Format(time.RFC3339Nano), ListenerDurable: listenerwire.ListenerDurable(*machine)}
	if snapshot.StreamID, err = client.StreamID(ctx); err != nil {
		return fmt.Errorf("read the stream's identity: %w", err)
	}
	js, err := jetstream.New(client.Connection())
	if err != nil {
		return err
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		return fmt.Errorf("read the stream %s: %w", bus.Stream, err)
	}
	lister := stream.ListConsumers(ctx)
	var infos []*jetstream.ConsumerInfo
	for info := range lister.Info() {
		infos = append(infos, info)
	}
	if err := lister.Err(); err != nil {
		return fmt.Errorf("list the consumers of %s: %w", bus.Stream, err)
	}
	slices.SortFunc(infos, func(a, b *jetstream.ConsumerInfo) int { return strings.Compare(a.Name, b.Name) })
	for position, info := range infos {
		if position > 0 && infos[position-1].Name == info.Name {
			return fmt.Errorf("the list named %s twice", info.Name)
		}
		snapshot.Positions = append(snapshot.Positions, listedPosition{
			Position: position,
			Name:     info.Name,
			AckFloor: bus.AckFloor(bus.ConsumerPosition{
				AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
				OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
				NumAckPending: info.NumAckPending,
			}),
			NumAckPending: info.NumAckPending,
			Created:       info.Created,
		})
	}
	snapshot.Total = len(snapshot.Positions)
	for _, set := range sets {
		snapshot.Sets = append(snapshot.Sets, snapshotSet{Name: set.name, Count: set.count})
		for index := range set.count {
			id := sessionID(set.name, index)
			stored, err := client.LastStoredMessage(ctx, bus.SessionResumeSubject(id))
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read the resume record of %s: %w", id, err)
			}
			var record bus.SessionResumeRecord
			if err := json.Unmarshal(stored.Data, &record); err != nil {
				return fmt.Errorf("read the resume record of %s: %w", id, err)
			}
			snapshot.Resume = append(snapshot.Resume, resumeObservation{Session: id, Floor: record.Floor, StreamID: record.StreamID})
		}
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("snapshot: %d consumers, %d resume records, stream %s, in %s\n", snapshot.Total, len(snapshot.Resume), snapshot.StreamID, *out)
	return nil
}

func readSnapshot(path string) (consumerSnapshot, error) {
	var snapshot consumerSnapshot
	data, err := os.ReadFile(path)
	if err != nil {
		return consumerSnapshot{}, err
	}
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return consumerSnapshot{}, fmt.Errorf("%s: %w", path, err)
	}
	return snapshot, nil
}

// setConsumers maps the consumer name of each session of the named sets among the snapshot's sets,
// or of every set when none is named, to its session id.
func (s consumerSnapshot) setConsumers(sets ...string) map[string]string {
	names := map[string]string{}
	for _, listed := range s.Sets {
		if len(sets) > 0 && !slices.Contains(sets, listed.Name) {
			continue
		}
		for index := range listed.Count {
			id := sessionID(listed.Name, index)
			if name, ok := bus.SessionConsumerName(id); ok {
				names[name] = id
			}
		}
	}
	return names
}

// position returns the consumer the snapshot lists under name.
func (s consumerSnapshot) position(name string) (listedPosition, bool) {
	for _, listed := range s.Positions {
		if listed.Name == name {
			return listed, true
		}
	}
	return listedPosition{}, false
}

// positionsByName maps each consumer the snapshot lists to its position.
func (s consumerSnapshot) positionsByName() map[string]listedPosition {
	byName := make(map[string]listedPosition, len(s.Positions))
	for _, listed := range s.Positions {
		byName[listed.Name] = listed
	}
	return byName
}

// resumeBySession maps each session the snapshot holds a resume record of to that record.
func (s consumerSnapshot) resumeBySession() map[string]resumeObservation {
	bySession := make(map[string]resumeObservation, len(s.Resume))
	for _, record := range s.Resume {
		bySession[record.Session] = record
	}
	return bySession
}

// preflight names how snapshot's layout differs from the one every case runs on, "" when it does
// not: position 0 the listener's durable, then the live set's consumers filling the rest of the
// first page (nats-server v2.15.1's JSApiListLimit, 256 positions), then the stale set's, every one
// of them a fixed-mode session consumer (bus.SessionConsumerName). A total above 0 is required too.
func preflight(snapshot consumerSnapshot, total int) string {
	live, stale := snapshot.setConsumers(liveSet), snapshot.setConsumers(staleSet)
	if len(live) != natsserver.JSApiListLimit-1 {
		return fmt.Sprintf("the live set holds %d sessions, want %d, the rest of the first page after the listener's durable", len(live), natsserver.JSApiListLimit-1)
	}
	if len(stale) == 0 {
		return "the snapshot names no stale set"
	}
	if total > 0 && snapshot.Total != total {
		return fmt.Sprintf("the stream holds %d consumers, want %d: the listener's durable, %d live and %d stale session consumers", snapshot.Total, total, len(live), len(stale))
	}
	if snapshot.Total <= len(live) {
		return fmt.Sprintf("the stream holds %d consumers, fewer than the listener's durable and %d live session consumers", snapshot.Total, len(live))
	}
	for index, listed := range snapshot.Positions {
		switch {
		case index == 0 && listed.Name != snapshot.ListenerDurable:
			return fmt.Sprintf("position 0 is %q, want the listener's durable %q", listed.Name, snapshot.ListenerDurable)
		case index > 0 && index <= len(live) && live[listed.Name] == "":
			return fmt.Sprintf("position %d is %q, want a live session's consumer", index, listed.Name)
		case index > len(live) && stale[listed.Name] == "":
			return fmt.Sprintf("position %d is %q, want a stale session's consumer", index, listed.Name)
		}
	}
	return ""
}

// runListRules checks the before snapshot's layout (preflight) and writes the case's rules for the
// proxy (listRules), with the consumer the case's sweep must reach and delete (Target) and the
// offsets a complete read of the list asks (ExpectedOffsets: 0, then each page at the last position
// of the page of 256 positions before it, as the listener's read asks each page after the first,
// until a page reaches the total). A layout that differs prints `INVALID <reason>` and exits 4.
//
//   - missing-only: positions 256 to 511 reported missing, all of them stale; the target is the
//     stale consumer at 512, the last position, which only a read that counts the missing names as
//     positions reaches. It needs the total 513.
//   - boundary: the live consumer at position 100 replaced by a stand-in, its name reported
//     missing, and every position after 256 reported missing; the target is the stale consumer at
//     256, the first position past the first page, which a read that counts the stand-in's empty
//     name as a position asks past.
//   - refusal: the first page refused, as a cluster with no meta leader refuses it; the grant
//     probe's page, past the end of the list, is answered as the server answers it.
func runListRules(args []string) error {
	flags := flag.NewFlagSet("listrules", flag.ContinueOnError)
	snapshotPath := flags.String("snapshot", "", "the case's before snapshot")
	caseName := flags.String("case", "", "missing-only, boundary or refusal")
	machine := flags.String("machine", machineID, "machine id the listener runs under")
	out := flags.String("out", "", "file to write the rules to")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("no -out")
	}
	snapshot, err := readSnapshot(*snapshotPath)
	if err != nil {
		return err
	}
	if durable := listenerwire.ListenerDurable(*machine); snapshot.ListenerDurable != durable {
		return fmt.Errorf("the snapshot names the durable %q, not %q of machine %q", snapshot.ListenerDurable, durable, *machine)
	}
	page := natsserver.JSApiListLimit
	rules := listRules{Case: *caseName}
	required := 0
	switch *caseName {
	case caseMissingOnly:
		required = 2*page + 1
	case caseBoundary, caseRefusal:
	default:
		return fmt.Errorf("-case %q: want missing-only, boundary or refusal", *caseName)
	}
	reason := preflight(snapshot, required)
	if reason == "" && *caseName == caseBoundary && snapshot.Total <= page {
		reason = fmt.Sprintf("the stream holds %d consumers, none at position %d to be the target", snapshot.Total, page)
	}
	if reason != "" {
		fmt.Printf("INVALID %s\n", reason)
		os.Exit(4)
	}
	names := func(from, to int) []string {
		picked := make([]string, 0, to-from)
		for _, listed := range snapshot.Positions[from:to] {
			picked = append(picked, listed.Name)
		}
		return picked
	}
	switch *caseName {
	case caseMissingOnly:
		rules.Missing = names(page, 2*page)
		rules.Target = snapshot.Positions[2*page].Name
	case caseBoundary:
		rules.Standin = names(standinPosition, standinPosition+1)
		rules.Missing = names(page+1, snapshot.Total)
		rules.Target = snapshot.Positions[page].Name
	case caseRefusal:
		rules.RefuseOffsets = []int{0}
	}
	for offset := 0; ; offset += page - 1 {
		rules.ExpectedOffsets = append(rules.ExpectedOffsets, offset)
		if offset+page >= snapshot.Total {
			break
		}
	}
	data, err := json.MarshalIndent(rules, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("rules %s: %d consumers, %d reported missing, %d stand-in, refused offsets %v, target %q, a complete read asks %v\n",
		rules.Case, snapshot.Total, len(rules.Missing), len(rules.Standin), rules.RefuseOffsets, rules.Target, rules.ExpectedOffsets)
	return nil
}
