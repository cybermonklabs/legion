package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type roleMessage struct {
	Key       string          `json:"key"`
	Sequence  uint64          `json:"sequence"`
	Stored    int64           `json:"stored"`
	Read      int64           `json:"read"`
	Operation string          `json:"operation"`
	Claim     store.RoleClaim `json:"claim"`
}

type claimEvidence struct {
	Session         string      `json:"session"`
	Instance        string      `json:"instance"`
	Claimed         int64       `json:"claimed"`
	Claim           roleMessage `json:"claim"`
	ReleaseStarted  int64       `json:"release_started,omitempty"`
	Released        int64       `json:"released,omitempty"`
	Marker          roleMessage `json:"marker,omitempty"`
	MarkerReadEnded int64       `json:"marker_read_ended,omitempty"`
	MarkerError     string      `json:"marker_error,omitempty"`
	Error           string      `json:"error,omitempty"`
}

func postJSONRoute(client *http.Client, url, path string, value any, answer any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	response, err := client.Post(url+path, "application/json", bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %d %s", path, response.StatusCode, body)
	}
	if answer != nil {
		return json.Unmarshal(body, answer)
	}
	return nil
}

func directRole(js nats.JetStreamContext, key string, accept func(roleMessage) bool) (roleMessage, error) {
	deadline := time.Now().Add(10 * time.Second)
	var last roleMessage
	for {
		message, err := js.GetLastMsg("KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+key, nats.DirectGet())
		if err == nil {
			last = roleMessage{Key: key, Sequence: message.Sequence, Stored: message.Time.UnixNano(), Read: time.Now().UnixNano(), Operation: message.Header.Get("KV-Operation")}
			if last.Operation == "" {
				last.Operation = "PUT"
				if err := json.Unmarshal(message.Data, &last.Claim); err != nil {
					return last, err
				}
			}
			if accept(last) {
				return last, nil
			}
		}
		if time.Now().After(deadline) {
			return last, fmt.Errorf("direct get of %s did not confirm its acknowledged write: last %+v, error %v", key, last, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// replicaWait bounds the wait for every member's copy of the role bucket to apply what a claims
// phase is about to read past. A copy still behind after it is a setup failure, which the claims
// command reports and the scenario reads as INVALID, never a marker the judge reads.
const replicaWait = 30 * time.Second

// replicaReads is a member's monitoring answer (/jsz?accounts=true&streams=true) as far as the rig
// reads it: each account's streams, each with the state of that server's own copy.
type replicaReads struct {
	Accounts []struct {
		Streams []struct {
			Name  string `json:"name"`
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		} `json:"stream_detail"`
	} `json:"account_details"`
}

// replicaApplied is the last sequence that the member whose monitoring port is monitor holds in its
// own copy of the role bucket's stream.
func replicaApplied(client *http.Client, monitor string) (uint64, error) {
	response, err := client.Get("http://127.0.0.1:" + monitor + "/jsz?accounts=true&streams=true")
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("member monitor %s answered %d", monitor, response.StatusCode)
	}
	var reads replicaReads
	if err := json.NewDecoder(response.Body).Decode(&reads); err != nil {
		return 0, err
	}
	for _, account := range reads.Accounts {
		for _, stream := range account.Streams {
			if stream.Name == "KV_"+bus.RoleClaimBucket {
				return stream.State.LastSeq, nil
			}
		}
	}
	return 0, fmt.Errorf("member monitor %s lists no copy of KV_%s", monitor, bus.RoleClaimBucket)
}

// awaitReplicas waits until each member's own copy of the role bucket's stream has applied through
// seq, as each member's monitoring port reports its local stream state, and prints what each copy
// held. A direct get is answered by any copy near enough to current (bus.KeyValue.Get), and the
// merge base's listener decides a release on what such a read answers, so a release sent before
// every copy applied its claim can meet a copy that answers the role unclaimed and delete nothing.
// Once every copy holds the claims, the release finds its claim whichever copy answers, so the
// markers the judge reads are the releases' own on every build.
func awaitReplicas(client *http.Client, monitors []string, seq uint64, what string) error {
	deadline := time.Now().Add(replicaWait)
	applied := make([]uint64, len(monitors))
	for {
		behind := false
		for i, monitor := range monitors {
			last, err := replicaApplied(client, monitor)
			if err != nil {
				return err
			}
			applied[i] = last
			behind = behind || last < seq
		}
		if !behind {
			fmt.Printf("every copy of KV_%s applied through %d %s: %v\n", bus.RoleClaimBucket, seq, what, applied)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the copies of KV_%s held %v, not through %d %s, after %s", bus.RoleClaimBucket, applied, seq, what, replicaWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// runClaims claims count roles through the listener's claim route, confirming each acknowledged
// claim by a direct get, and with -release then releases each through the unsubscribe route of
// the process that claimed it and reads its marker by a direct get. With -monitors it first waits
// until every member's copy of the role bucket holds the stream's last record, and releases only
// once every copy holds every claim (awaitReplicas); a release needs it.
func runClaims(args []string) error {
	flags := flag.NewFlagSet("claims", flag.ContinueOnError)
	url := flags.String("url", "", "listener URL")
	natsURL := flags.String("nats", "", "NATS URL")
	monitors := flags.String("monitors", "", "comma-separated monitoring ports of the cluster's members, whose copies of the role bucket each phase waits for")
	set := flags.String("set", "base", "claimant session set")
	count := flags.Int("count", 1000, "number of distinct roles")
	role := flags.String("role", "", "one exact role; requires count=1")
	release := flags.Bool("release", false, "release each role through unsubscribe and directly read its marker")
	out := flags.String("out", "", "JSON output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *count <= 0 || (*role != "" && *count != 1) {
		return fmt.Errorf("invalid role count")
	}
	if *release && *monitors == "" {
		return errors.New("-release needs -monitors: a release is sent only once every member's copy holds its claim")
	}
	conn, js, err := connect(*natsURL)
	if err != nil {
		return err
	}
	defer conn.Close()
	client := &http.Client{Timeout: 30 * time.Second}
	var members []string
	if *monitors != "" {
		members = strings.Split(*monitors, ",")
		state, err := readStream(conn, "KV_"+bus.RoleClaimBucket)
		if err != nil {
			return err
		}
		if err := awaitReplicas(client, members, state.Info.State.LastSeq, "before the claims"); err != nil {
			return err
		}
	}
	keyOf := func(index int) string {
		if *role != "" {
			return *role
		}
		return fmt.Sprintf("refill-%s-%d", *set, index)
	}
	proofs := make([]claimEvidence, *count)
	// each runs work on every proof that has no error yet, on eight workers, and records the error
	// work returns on its proof.
	each := func(work func(index int, proof *claimEvidence) error) {
		jobs := make(chan int)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for index := range jobs {
					proof := &proofs[index]
					if proof.Error != "" {
						continue
					}
					if err := work(index, proof); err != nil {
						proof.Error = err.Error()
					}
				}
			})
		}
		for index := range *count {
			jobs <- index
		}
		close(jobs)
		wg.Wait()
	}
	each(func(index int, proof *claimEvidence) error {
		key := keyOf(index)
		proof.Session, proof.Instance = sessionID(*set, index), "refill-"+*set
		claim := struct {
			Session  string `json:"session_id"`
			Role     string `json:"role"`
			Instance string `json:"client_instance_id"`
		}{proof.Session, key, proof.Instance}
		err := postJSONRoute(client, *url, "/v1/roles/set", claim, nil)
		proof.Claimed = time.Now().UnixNano()
		if err != nil {
			return err
		}
		proof.Claim, err = directRole(js, key, func(m roleMessage) bool {
			return m.Operation == "PUT" && m.Claim.HolderSessionID == proof.Session && m.Claim.ClientInstanceID == proof.Instance
		})
		return err
	})
	claimed, newest := true, uint64(0)
	for index := range proofs {
		claimed = claimed && proofs[index].Error == ""
		newest = max(newest, proofs[index].Claim.Sequence)
	}
	var waitErr error
	if *release && claimed {
		waitErr = awaitReplicas(client, members, newest, "before the releases")
	}
	if *release && claimed && waitErr == nil {
		each(func(index int, proof *claimEvidence) error {
			key := keyOf(index)
			proof.ReleaseStarted = time.Now().UnixNano()
			topic := contracts.RoleTopicPrefix + key
			var answer listenerwire.UnsubscribeResponse
			err := postJSONRoute(client, *url, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{SessionID: proof.Session, Topics: []string{topic}, ClientInstanceID: proof.Instance}, &answer)
			proof.Released = time.Now().UnixNano()
			if err == nil && !slices.Contains(answer.Removed, topic) {
				err = fmt.Errorf("release of %s did not remove its role topic: %v", key, answer.Removed)
			}
			if err != nil {
				return err
			}
			proof.Marker, err = directRole(js, key, func(m roleMessage) bool {
				return m.Sequence > proof.Claim.Sequence && (m.Operation == "DEL" || m.Operation == "PURGE")
			})
			proof.MarkerReadEnded = time.Now().UnixNano()
			if err != nil {
				proof.MarkerError = err.Error()
			}
			return nil
		})
	}
	if err := writeJSON(*out, proofs); err != nil {
		return err
	}
	if waitErr != nil {
		return waitErr
	}
	for index := range proofs {
		if proofs[index].Error != "" {
			return fmt.Errorf("%s: %s", proofs[index].Session, proofs[index].Error)
		}
	}
	return nil
}
