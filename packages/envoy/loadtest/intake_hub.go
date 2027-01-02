package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

const (
	intakeHandledValue = "handled"
	intakeBrokenValue  = "loadgen-always-fails"
	intakeRetryValue   = "retryable"
	intakeHubWait      = 10 * time.Second
	intakeWatchSilence = 2 * time.Minute
)

func intakeHandledKey(route, id string) string {
	return fmt.Sprintf("%s.%x", route, sha256.Sum256([]byte(id)))
}

type handledDelivery struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

type intakeHandledRecord struct {
	Accepted int            `json:"accepted"`
	Handled  int            `json:"handled"`
	Others   map[string]int `json:"others"`
	Absent   int            `json:"absent"`
}

func acceptedKeys(accepted io.Reader) (map[string]string, error) {
	keys := map[string]string{}
	err := eachLine(accepted, "-accepted", func(line string) error {
		var d acceptedDelivery
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			return err
		}
		if d.ID == "" {
			return errors.New("it names no delivery")
		}
		route := webhookGitHubRoute
		if d.Route != "" {
			route = d.Route
		}
		keys[intakeHandledKey(route, d.ID)] = d.ID
		return nil
	})
	return keys, err
}

func writeHandled(kv nats.KeyValue, keys map[string]string, out io.Writer) (intakeHandledRecord, error) {
	record := intakeHandledRecord{Accepted: len(keys), Others: map[string]int{}}
	watch, err := kv.WatchAll(nats.IgnoreDeletes())
	if err != nil {
		return record, err
	}
	defer func() { _ = watch.Stop() }()
	lines := json.NewEncoder(out)
	found := 0
	silence := time.NewTimer(intakeWatchSilence)
	defer silence.Stop()
	for {
		silence.Reset(intakeWatchSilence)
		select {
		case <-silence.C:
			return record, fmt.Errorf("the hub sent no entry of %s for %s before the last one", intakeHandledBucket, intakeWatchSilence)
		case entry, open := <-watch.Updates():
			if !open {
				return record, fmt.Errorf("the watch of %s ended before its last entry", intakeHandledBucket)
			}
			if entry == nil {
				record.Absent = len(keys) - found
				return record, nil
			}
			id, owed := keys[entry.Key()]
			if !owed {
				continue
			}
			found++
			if value := string(entry.Value()); value != intakeHandledValue {
				state, _, _ := strings.Cut(value, " ")
				record.Others[state]++
				continue
			}
			record.Handled++
			if err := lines.Encode(handledDelivery{ID: id, At: entry.Created().UTC()}); err != nil {
				return record, err
			}
		}
	}
}

func openIntakeHub(url, name string) (*nats.Conn, nats.JetStreamContext, error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-"+name))
	if err != nil {
		return nil, nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	js, err := nc.JetStream(nats.MaxWait(intakeHubWait))
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	return nc, js, nil
}

func runIntakeHandled(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-handled", "-nats <url> -accepted <file> -out <file>",
		"Writes {\"id\",\"at\"} for each delivery of loadgen webhooks -accepted that the listener handled, and when. The proof is the\n"+
			"bucket "+intakeHandledBucket+": its key is the route and the SHA-256 of the delivery's id, and only the value \""+intakeHandledValue+"\" says that the\n"+
			"handler ended. It prints {\"accepted\",\"handled\",\"others\",\"absent\"}: others counts the owed keys with another value. The\n"+
			"bucket keeps a key for "+intakeHandledAge.String()+".")
	natsURL := fs.String("nats", "", "the hub (required)")
	acceptedPath := fs.String("accepted", "", "loadgen webhooks' -accepted file (required)")
	out := fs.String("out", "", "where the lines are written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "" || *acceptedPath == "" || *out == "":
		return errors.New("-nats, -accepted and -out are required")
	}
	accepted, err := os.Open(*acceptedPath)
	if err != nil {
		return err
	}
	defer func() { _ = accepted.Close() }()
	keys, err := acceptedKeys(accepted)
	if err != nil {
		return err
	}
	nc, js, err := openIntakeHub(*natsURL, "intake-handled")
	if err != nil {
		return err
	}
	defer nc.Close()
	kv, err := js.KeyValue(intakeHandledBucket)
	if err != nil {
		return fmt.Errorf("open the bucket %s: %w", intakeHandledBucket, err)
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	lines := bufio.NewWriter(f)
	record, err := writeHandled(kv, keys, lines)
	if err := errors.Join(err, lines.Flush(), f.Close()); err != nil {
		_ = os.Remove(*out)
		return err
	}
	return json.NewEncoder(stdout).Encode(record)
}

func notCurrent(info *nats.StreamInfo) string {
	want := info.Config.Replicas - 1
	if want < 1 {
		return ""
	}
	if info.Cluster == nil || info.Cluster.Leader == "" {
		return "no leader"
	}
	current := 0
	for _, peer := range info.Cluster.Replicas {
		if peer.Current && !peer.Offline {
			current++
		}
	}
	if current < want {
		return fmt.Sprintf("%d of %d followers current", current, want)
	}
	return ""
}

func runIntakeCurrent(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-current", "-nats <url>",
		"Reads each stream of the hub once and ends with an error unless each has a leader and all its other replicas are\n"+
			"current: only then can the next server of the hub restart.")
	natsURL := fs.String("nats", "", "the hub (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "":
		return errors.New("-nats is required")
	}
	nc, js, err := openIntakeHub(*natsURL, "intake-current")
	if err != nil {
		return err
	}
	defer nc.Close()
	streams := 0
	var behind []string
	for name := range js.StreamNames() {
		streams++
		info, err := js.StreamInfo(name)
		if err != nil {
			behind = append(behind, fmt.Sprintf("%s: %v", name, err))
		} else if why := notCurrent(info); why != "" {
			behind = append(behind, name+": "+why)
		}
	}
	if streams == 0 {
		return errors.New("the hub named no stream")
	}
	if len(behind) > 0 {
		return fmt.Errorf("%d of %d streams are not current: %s", len(behind), streams, strings.Join(behind, "; "))
	}
	_, err = fmt.Fprintf(stdout, "%d streams current\n", streams)
	return err
}

type intakeBadEvent struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Answer string    `json:"answer"`
}

type intakeBadRecord struct {
	Refused intakeBadEvent `json:"refused"`
	Failing intakeBadEvent `json:"failing"`
	Marker  string         `json:"marker"`
}

func postSigned(ctx context.Context, client *http.Client, url, secret, event, delivery string, body []byte) (intakeBadEvent, error) {
	bad := intakeBadEvent{ID: delivery, At: time.Now().UTC()}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return bad, err
	}
	signGitHub(req, secret, event, delivery, body)
	resp, err := client.Do(req)
	if err != nil {
		return bad, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	bad.Answer = strconv.Itoa(resp.StatusCode)
	if !acknowledged(bad.Answer) {
		return bad, fmt.Errorf("delivery %s got %s, so it is not in the queue", delivery, bad.Answer)
	}
	return bad, nil
}

func sendBadEvents(ctx context.Context, client *http.Client, kv nats.KeyValue, url, secret string, now time.Time) (intakeBadRecord, error) {
	record := intakeBadRecord{Marker: "loadgen-body-" + strconv.FormatInt(now.UnixNano(), 36)}
	mark := `,"loadgen_marker":"` + record.Marker + `"`
	refused := webhookDraw{event: "issue_comment", action: "created", head: madeHead(1), at: now, run: now.UnixNano()}
	failing := refused
	failing.seq = 1
	body, err := webhookBody(failing)
	if err != nil {
		return record, err
	}
	if record.Refused, err = postSigned(ctx, client, url, secret, refused.event, refused.guid(), []byte(`{"action":"created"`+mark)); err != nil {
		return record, fmt.Errorf("the event that is refused for good: %w", err)
	}
	if _, err := kv.PutString(intakeHandledKey(webhookGitHubRoute, failing.guid()), intakeBrokenValue); err != nil {
		return record, fmt.Errorf("break the state of the event that always fails: %w", err)
	}
	body = append(body[:len(body)-1], mark+"}"...)
	if record.Failing, err = postSigned(ctx, client, url, secret, failing.event, failing.guid(), body); err != nil {
		return record, fmt.Errorf("the event that always fails: %w", err)
	}
	return record, nil
}

func repairFailing(kv nats.KeyValue, record intakeBadRecord) error {
	if record.Failing.ID == "" {
		return errors.New("-repair names no failing event")
	}
	_, err := kv.PutString(intakeHandledKey(webhookGitHubRoute, record.Failing.ID), intakeRetryValue)
	return err
}

func runIntakeBad(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-bad", "-nats <url> {-listener <url> -secret-file <path> -out <file> | -repair <file>}",
		"Sends the two bad events of the webhook intake's check, both signed as GitHub signs, to the receiver. One has a body\n"+
			"that is no JSON, which the handler refuses for good. The other is a sound comment, and its key in "+intakeHandledBucket+"\n"+
			"holds a word that the handler does not know, so the handler fails on this one event at each try, and on no other.\n"+
			"It writes and prints {\"refused\":{\"id\",\"at\",\"answer\"},\"failing\":{\"id\",\"at\",\"answer\"},\"marker\"}. Both bodies hold\n"+
			"the marker, so a text without it quotes neither of them whole.\n"+
			"With -repair it sends nothing: it gives the failing event of such a record a state that the handler knows, so the\n"+
			"handler takes it at the next try.")
	url := fs.String("listener", "", "the receiver's GitHub route, http://<receiver>/webhook/github (required without -repair)")
	secretFile := fs.String("secret-file", "", "file holding the GitHub webhook secret (required without -repair)")
	natsURL := fs.String("nats", "", "the hub (required)")
	out := fs.String("out", "", "where the record is written (required without -repair)")
	repair := fs.String("repair", "", "the record of the bad events whose failing one is repaired")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "":
		return errors.New("-nats is required")
	case *repair != "" && (*url != "" || *secretFile != "" || *out != ""):
		return errors.New("-repair sends nothing, so it takes no -listener, -secret-file or -out")
	case *repair == "" && (*url == "" || *secretFile == "" || *out == ""):
		return errors.New("-listener, -secret-file and -out are required without -repair")
	}
	var secret string
	if err := readCredentials(credentialFile{"-secret", "-secret-file", *secretFile, &secret}); err != nil {
		return err
	}
	nc, js, err := openIntakeHub(*natsURL, "intake-bad")
	if err != nil {
		return err
	}
	defer nc.Close()
	kv, err := js.KeyValue(intakeHandledBucket)
	if err != nil {
		return fmt.Errorf("open the bucket %s: %w", intakeHandledBucket, err)
	}
	if *repair != "" {
		broken, err := readIntakeFile[intakeBadRecord](filepath.Dir(*repair), filepath.Base(*repair))
		if err != nil {
			return fmt.Errorf("-repair: %w", err)
		}
		return repairFailing(kv, broken)
	}
	record, err := sendBadEvents(context.Background(), &http.Client{Timeout: 30 * time.Second}, kv, *url, secret, time.Now())
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, record); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(record)
}
