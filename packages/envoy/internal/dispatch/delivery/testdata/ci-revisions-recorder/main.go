// Command ci-revisions-recorder records a fixture of intake's CI evidence revisions,
// ci-revisions.jsonl beside this directory, for cmd/dispatch's
// TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest to publish again on a running server:
// it pulls the messages a durable on the revisions stream holds and writes one JSON line for each,
// in the order the durable delivers them,
//
//	{"subject":"<the message's subject>","data":"<the standard base64 of its payload>"}
//
// A revision's text is its JSON compressed with deflate (cievidence.EncodeRevision), so a payload
// can hold any byte, a newline and a carriage return among them: a file of one payload a line
// cannot be split back into its messages. `nats consumer next --raw` also ends each payload it
// prints with a newline the publisher never sent, and prints no subject. Base64 in a JSON line keeps
// the exact bytes the publisher sent, and the line keeps the subject it sent them on, so the test
// publishes each message as it was published.
//
// Run it from packages/envoy:
//
//	go run ./internal/dispatch/delivery/testdata/ci-revisions-recorder --server <URL>
//
// It connects to --server as the URL's own user, password or token say, binds the existing durable
// --durable on --stream with nats.Bind and creates, changes and deletes no stream and no consumer.
// It fetches until a fetch finds no message within --wait, which it takes as the durable drained,
// or until it holds --count messages. It acknowledges each message once that message's line is in
// the file, and writes the file whole into a temporary file beside --out, renamed over --out once
// every line is there, so a run that fails leaves --out as it was. A run that fails after it has
// acknowledged a message keeps the temporary file, then the one copy of those messages, and names
// it. Last it prints how many lines it wrote and where.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

// fetchBatch is the most messages one fetch asks for: each is acknowledged as soon as its line is
// written, well inside the durable's acknowledgement wait.
const fetchBatch = 100

// line is one line of the fixture. encoding/json writes a []byte as its standard base64.
type line struct {
	Subject string `json:"subject"`
	Data    []byte `json:"data"`
}

func main() {
	flags := flag.NewFlagSet("ci-revisions-recorder", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "usage: go run ./internal/dispatch/delivery/testdata/ci-revisions-recorder --server <URL> [flags]")
		fmt.Fprintln(flags.Output(), "Pulls a durable on intake's CI evidence revisions stream into a fixture of its revisions,")
		fmt.Fprintln(flags.Output(), `one line {"subject":…,"data":<base64 of the payload>} a message, acknowledging each once written.`)
		flags.PrintDefaults()
	}
	server := flags.String("server", "", "the NATS URL (required)")
	out := flags.String("out", "internal/dispatch/delivery/testdata/ci-revisions.jsonl", "the fixture to write, relative to the working directory")
	stream := flags.String("stream", cievidence.RevisionsStream, "the revisions stream")
	durable := flags.String("durable", cievidence.DispatchDurable, "the existing durable on the stream to pull")
	count := flags.Int("count", 1000, "the most messages to record")
	wait := flags.Duration("wait", 5*time.Second, "how long a fetch waits for the next message before the stream counts as drained")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if *server == "" || *count <= 0 || *wait <= 0 || flags.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ci-revisions-recorder: --server, a positive --count and a positive --wait are required, and no argument")
		flags.Usage()
		os.Exit(2)
	}
	written, err := record(*server, *stream, *durable, *out, *count, *wait)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ci-revisions-recorder: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d lines to %s\n", written, *out)
}

// record pulls at most count messages from durable on stream at server into the fixture out, and
// answers how many lines it wrote.
func record(server, stream, durable, out string, count int, wait time.Duration) (int, error) {
	conn, err := natsgo.Connect(server, natsgo.Name("ci-revisions-recorder"))
	if err != nil {
		return 0, fmt.Errorf("connect to %s: %w", server, err)
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return 0, fmt.Errorf("open JetStream: %w", err)
	}
	// nats.go binds a pull subscription only on the subject the durable filters on, so the bind
	// reads that subject from the durable itself.
	info, err := js.ConsumerInfo(stream, durable)
	if err != nil {
		return 0, fmt.Errorf("read the durable %s on %s: %w", durable, stream, err)
	}
	sub, err := js.PullSubscribe(info.Config.FilterSubject, durable, natsgo.Bind(stream, durable))
	if err != nil {
		return 0, fmt.Errorf("bind the durable %s on %s: %w", durable, stream, err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	file, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".*")
	if err != nil {
		return 0, fmt.Errorf("make the temporary file beside %s: %w", out, err)
	}
	acked, err := pull(sub, file, count, wait)
	if err == nil {
		err = file.Chmod(0o644)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), out)
	}
	if err != nil {
		if acked == 0 {
			_ = os.Remove(file.Name())
			return 0, err
		}
		// The durable holds the acknowledged messages no more: the temporary file is their one copy.
		return 0, fmt.Errorf("%w; the durable no longer holds the %d messages acknowledged, whose lines %s keeps", err, acked, file.Name())
	}
	return acked, nil
}

// pull fetches from sub until a fetch finds no message within wait or count messages are recorded,
// writes each message's line to file and then acknowledges the message, and answers how many
// messages it acknowledged: on success, each line of file.
func pull(sub *natsgo.Subscription, file *os.File, count int, wait time.Duration) (int, error) {
	acked := 0
	for acked < count {
		msgs, err := sub.Fetch(min(count-acked, fetchBatch), natsgo.MaxWait(wait))
		if errors.Is(err, natsgo.ErrTimeout) {
			return acked, nil
		}
		if err != nil {
			return acked, fmt.Errorf("fetch after %d messages: %w", acked, err)
		}
		for _, msg := range msgs {
			data := msg.Data
			if data == nil {
				// encoding/json writes a nil []byte as null: an empty payload is "".
				data = []byte{}
			}
			text, err := json.Marshal(line{Subject: msg.Subject, Data: data})
			if err != nil {
				return acked, fmt.Errorf("encode the message on %s: %w", msg.Subject, err)
			}
			if _, err := file.Write(append(text, '\n')); err != nil {
				return acked, fmt.Errorf("write %s: %w", file.Name(), err)
			}
			if err := msg.AckSync(); err != nil {
				return acked, fmt.Errorf("acknowledge the message on %s: %w", msg.Subject, err)
			}
			acked++
		}
	}
	return acked, nil
}
