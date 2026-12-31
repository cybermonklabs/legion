package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	idsListed         = 50
	receiptsReadLimit = 15 * time.Minute
	receiptWaitLimit  = 30 * time.Second

	productionMemoryBytes = 48 << 30
	steadyMemoryBytes     = productionMemoryBytes * 7 / 10
)

type idList struct {
	Count int      `json:"count"`
	IDs   []string `json:"ids"`
}

type receiptReading struct {
	NotRead         string `json:"not_read,omitempty"`
	IDsSent         int    `json:"ids_sent"`
	MessagesStored  int    `json:"messages_stored"`
	IDsStored       int    `json:"ids_stored"`
	SentNotStored   idList `json:"sent_not_stored"`
	StoredNotSent   idList `json:"stored_not_sent"`
	StoredMoreOften idList `json:"stored_more_than_once"`
}

type serverMemory struct {
	Phase   string `json:"phase"`
	Server  int    `json:"server"`
	Reads   int    `json:"reads"`
	NotRead int    `json:"not_read"`
	Highest *int64 `json:"highest_bytes"`
}

type memoryReading struct {
	NotRead     string         `json:"not_read,omitempty"`
	SteadyLimit int64          `json:"steady_limit_bytes"`
	LimitOf     string         `json:"steady_limit_of"`
	Judges      string         `json:"judges"`
	Servers     []serverMemory `json:"servers"`
}

type readingsResult struct {
	Receipts receiptReading `json:"receipts"`
	Memory   memoryReading  `json:"nats_memory"`
}

func readings(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("readings", flag.ContinueOnError)
	url := flags.String("nats", "", "a NATS server URL")
	memoryPath := flags.String("memory", "", "the servers' memory, one JSON line for each read")
	phasesPath := flags.String("phases", "", "the run's marks: name, event and time, tab separated")
	out := flags.String("out", "", "where the readings' JSON goes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *url == "" || *memoryPath == "" || *phasesPath == "" || *out == "" || flags.NArg() == 0 {
		return errors.New("readings needs -nats, -memory, -phases, -out and the files of sent deliveries")
	}
	result := readingsResult{Receipts: readReceipts(ctx, *url, flags.Args()), Memory: readMemory(*memoryPath, *phasesPath)}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, string(body))
	return os.WriteFile(*out, append(body, '\n'), 0o644)
}

func readReceipts(ctx context.Context, url string, sentPaths []string) receiptReading {
	ctx, cancel := context.WithTimeout(ctx, receiptsReadLimit)
	defer cancel()
	sent, err := sentIDs(sentPaths)
	if err != nil {
		return receiptReading{NotRead: err.Error()}
	}
	stored, err := storedReceipts(ctx, url)
	if err != nil {
		return receiptReading{NotRead: err.Error(), IDsSent: len(sent)}
	}
	return compareReceipts(sent, stored)
}

// copiedToReceipts is the listener's own rule for the deliveries that it stores with a receipt
// (contracts.GithubCICopy): the CI kinds of the intake, and what moves in a merge queue.
func copiedToReceipts(event, action string) bool {
	_, ci := ciKinds[event]
	return ci || event == "merge_group" || event == "pull_request" && (action == "enqueued" || action == "dequeued")
}

func sentIDs(paths []string) (map[string]bool, error) {
	ids := map[string]bool{}
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		lines := json.NewDecoder(file)
		for {
			var line sentLine
			if err = lines.Decode(&line); err != nil {
				break
			}
			if copiedToReceipts(line.Event, line.Action) && !line.BadSignature {
				ids[line.GUID] = true
			}
		}
		file.Close()
		if !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return ids, nil
}

func storedReceipts(ctx context.Context, url string) (map[string]int, error) {
	nc, err := nats.Connect(url)
	if err != nil {
		return nil, err
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return nil, err
	}
	info, err := js.StreamInfo(cievidence.ReceiptsStream, nats.Context(ctx))
	if err != nil {
		return nil, err
	}
	stored := map[string]int{}
	if info.State.Msgs == 0 {
		return stored, nil
	}
	sub, err := js.SubscribeSync(cievidence.ReceiptsSubjects, nats.OrderedConsumer(), nats.BindStream(cievidence.ReceiptsStream))
	if err != nil {
		return nil, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	for {
		wait, cancel := context.WithTimeout(ctx, receiptWaitLimit)
		msg, err := sub.NextMsgWithContext(wait)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("after %d of %d receipts: %w", len(stored), info.State.Msgs, err)
		}
		at, err := msg.Metadata()
		if err != nil {
			return nil, err
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			return nil, fmt.Errorf("the receipt at sequence %d: %w", at.Sequence.Stream, err)
		}
		stored[envelope.SourceEventID]++
		if at.Sequence.Stream >= info.State.LastSeq {
			return stored, nil
		}
	}
}

func compareReceipts(sent map[string]bool, stored map[string]int) receiptReading {
	result := receiptReading{IDsSent: len(sent), IDsStored: len(stored)}
	var missing, unsent, double []string
	for id := range sent {
		if stored[id] == 0 {
			missing = append(missing, id)
		}
	}
	for id, times := range stored {
		result.MessagesStored += times
		if !sent[id] {
			unsent = append(unsent, id)
		}
		if times > 1 {
			double = append(double, id)
		}
	}
	result.SentNotStored, result.StoredNotSent, result.StoredMoreOften = listIDs(missing), listIDs(unsent), listIDs(double)
	return result
}

func listIDs(ids []string) idList {
	slices.Sort(ids)
	return idList{Count: len(ids), IDs: append([]string{}, ids[:min(len(ids), idsListed)]...)}
}

func readMemory(path, phasesPath string) memoryReading {
	result := memoryReading{SteadyLimit: steadyMemoryBytes, LimitOf: "70% of the 48 GiB that the container of each production server has",
		Judges: "nothing: the three servers share one container in this rig", Servers: []serverMemory{}}
	marks, err := readMarks(phasesPath)
	if err != nil {
		result.NotRead = err.Error()
		return result
	}
	file, err := os.Open(path)
	if err != nil {
		result.NotRead = err.Error()
		return result
	}
	defer file.Close()
	for lines := json.NewDecoder(file); ; {
		var one struct {
			Time   time.Time `json:"time"`
			Server int       `json:"server"`
			Mem    *int64    `json:"mem"`
		}
		if err := lines.Decode(&one); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			result.NotRead = err.Error()
			return result
		}
		phase := phaseAt(marks, one.Time)
		i := slices.IndexFunc(result.Servers, func(s serverMemory) bool { return s.Phase == phase && s.Server == one.Server })
		if i < 0 {
			i = len(result.Servers)
			result.Servers = append(result.Servers, serverMemory{Phase: phase, Server: one.Server})
		}
		server := &result.Servers[i]
		if one.Mem == nil {
			server.NotRead++
			continue
		}
		server.Reads++
		if server.Highest == nil || *one.Mem > *server.Highest {
			server.Highest = one.Mem
		}
	}
	if len(result.Servers) == 0 {
		result.NotRead = "no read of the servers' memory"
	}
	return result
}

func phaseAt(marks map[[2]string]time.Time, at time.Time) string {
	var begun []string
	for mark, start := range marks {
		if mark[1] == "start" && mark[0] != "rebind" && mark[0] != "live-sampled" && !start.After(at) {
			begun = append(begun, mark[0])
		}
	}
	if len(begun) == 0 {
		return "before the first phase"
	}
	return slices.MaxFunc(begun, func(a, b string) int {
		return cmp.Or(marks[[2]string{a, "start"}].Compare(marks[[2]string{b, "start"}]), strings.Compare(a, b))
	})
}
