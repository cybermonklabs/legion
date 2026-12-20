package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// markerAge is the production purge age of role and interest delete markers
// (store.roleMarkerPurgeAge and store.interestMarkerPurgeAge, 10 * bus.RequestTimeout).
const markerAge = 10 * bus.RequestTimeout

var liveBuckets = map[string]string{"sessions": bus.SessionBucket, "interests": bus.InterestBucket, "known": bus.KnownSessionBucket, "roles": bus.RoleClaimBucket}
var liveWatchers = map[string]string{"sessions": "session registry", "interests": "interest registry", "known": "known session store", "roles": "role claims"}
var liveWatcherOrder = []string{"interests", "roles", "sessions", "known"}

type streamEvidence struct {
	At         int64           `json:"at"`
	ServerTime time.Time       `json:"server_time"`
	Info       nats.StreamInfo `json:"info"`
}

type writeEvidence struct {
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	Revision  uint64 `json:"revision"`
	Acked     int64  `json:"acked"`
	Operation string `json:"operation"`
}

type changeEvidence struct {
	Started int64                     `json:"started"`
	Before  map[string]streamEvidence `json:"before"`
	Writes  []writeEvidence           `json:"writes"`
	After   map[string]streamEvidence `json:"after"`
	Floor   uint64                    `json:"floor,omitempty"`
	Ended   int64                     `json:"ended"`
}

func writeJSON(path string, value any) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(value)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func readJSON(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(file).Decode(value)
}

func readStream(conn *nats.Conn, stream string) (streamEvidence, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return streamEvidence{}, err
	}
	var response struct {
		*nats.StreamInfo
		Time  time.Time      `json:"ts"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &response); err != nil {
		return streamEvidence{}, err
	}
	if response.Error != nil {
		return streamEvidence{}, response.Error
	}
	if response.StreamInfo == nil || response.Config.Name != stream {
		return streamEvidence{}, fmt.Errorf("stream %s: incomplete info %s", stream, answer.Data)
	}
	return streamEvidence{At: time.Now().UnixNano(), ServerTime: response.Time, Info: *response.StreamInfo}, nil
}

func bucketStates(conn *nats.Conn, kinds string) (map[string]streamEvidence, error) {
	states := make(map[string]streamEvidence)
	for _, kind := range strings.Split(kinds, ",") {
		bucket, ok := liveBuckets[kind]
		if !ok {
			return nil, fmt.Errorf("unknown bucket %q", kind)
		}
		state, err := readStream(conn, "KV_"+bucket)
		if err != nil {
			return nil, err
		}
		states[kind] = state
	}
	return states, nil
}

func runLiveState(args []string) error {
	flags := flag.NewFlagSet("state", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	buckets := flags.String("buckets", "sessions,interests,roles,known", "buckets to retain")
	out := flags.String("out", "", "JSON output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	conn, _, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	states, err := bucketStates(conn, *buckets)
	if err != nil {
		return err
	}
	return writeJSON(*out, states)
}

// runChange makes the bounded outage writes or a real unfiltered sequence purge, and records each
// acknowledged write with every bucket's stream state before and after them: the resume judge
// counts each bucket's writes against those two states.
func runChange(args []string) error {
	flags := flag.NewFlagSet("change", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	phase := flags.String("phase", "outage", "outage or gap")
	out := flags.String("out", "", "JSON output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *phase != "outage" && *phase != "gap" {
		return errors.New("phase must be outage or gap")
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	proof := changeEvidence{Started: time.Now().UnixNano()}
	proof.Before, err = bucketStates(conn, "sessions,interests,roles,known")
	if err != nil {
		return err
	}
	publish := func(kind, key, operation string, value any) (uint64, error) {
		msg := nats.NewMsg("$KV." + liveBuckets[kind] + "." + key)
		if operation != "PUT" {
			msg.Header.Set("KV-Operation", operation)
		} else {
			msg.Data, err = json.Marshal(value)
			if err != nil {
				return 0, err
			}
		}
		ack, err := js.PublishMsg(msg)
		if err != nil {
			return 0, err
		}
		proof.Writes = append(proof.Writes, writeEvidence{kind, key, ack.Sequence, time.Now().UnixNano(), operation})
		return ack.Sequence, nil
	}
	now := time.Now().UnixMilli()
	if *phase == "outage" {
		for _, kind := range []string{"sessions", "interests"} {
			for _, row := range []struct {
				set            string
				index, variant int
				operation      string
			}{{"put", 0, 1, "PUT"}, {"base", 19998, 2, "PUT"}, {"base", 19999, 1, "DEL"}} {
				set := recordSet{name: row.set, count: row.index + 1, variant: row.variant}
				var value any = sessionRecord(set, row.index, now)
				if kind == "interests" {
					value = interestRecord(set, row.index, now, "")
				}
				if _, err := publish(kind, sessionID(row.set, row.index), row.operation, value); err != nil {
					return err
				}
			}
		}
		claim := store.RoleClaim{HolderSessionID: sessionID("base", 1000), ClaimedAt: now, RenewedAt: now, ClientInstanceID: "refill-resume", GrantID: id.New()}
		if _, err := publish("roles", "refill-new", "PUT", claim); err != nil {
			return err
		}
		if _, err := publish("roles", "refill-base-4", "DEL", nil); err != nil {
			return err
		}
	} else {
		for index := range 2 {
			seq, err := publish("sessions", sessionID("gap", index), "PUT", sessionRecord(recordSet{name: "gap", count: 2, variant: 1}, index, now))
			if err != nil {
				return err
			}
			proof.Floor = seq
		}
		if err := js.PurgeStream("KV_"+bus.SessionBucket, &nats.StreamPurgeRequest{Sequence: proof.Floor}); err != nil {
			return err
		}
	}
	proof.After, err = bucketStates(conn, "sessions,interests,roles,known")
	if err != nil {
		return err
	}
	proof.Ended = time.Now().UnixNano()
	return writeJSON(*out, proof)
}

func runDeleteStream(args []string) error {
	flags := flag.NewFlagSet("delete-stream", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	stream := flags.String("stream", "", "fixture stream")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *stream != "KV_"+bus.SessionBucket && *stream != "KV_"+bus.InterestBucket {
		return errors.New("only the two restored fixture streams may be deleted")
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := bustest.RequireFixtureServer(js); err != nil {
		return err
	}
	return js.DeleteStream(*stream)
}

func runAccountKeeper(args []string) error {
	flags := flag.NewFlagSet("account-keeper", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = js.AddStream(&nats.StreamConfig{Name: "REFILL_ACCOUNT_KEEPER", Subjects: []string{"refill.account.keeper"}, Storage: nats.FileStorage})
	return err
}

func raftGroup(info nats.StreamInfo) string {
	if info.Cluster == nil {
		return ""
	}
	return info.Cluster.RaftGroup
}

func sessionStillLive(seeded, now int64) bool {
	return seeded > 0 && now-seeded < int64(session.LiveWindow)
}
