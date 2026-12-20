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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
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

func eachClaim(proofs []claimEvidence, work func(int, *claimEvidence) (bool, error)) {
	jobs := make(chan int)
	var stopped atomic.Bool
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for index := range jobs {
				proof := &proofs[index]
				if proof.Error != "" || stopped.Load() {
					continue
				}
				stop, err := work(index, proof)
				if err != nil {
					proof.Error = err.Error()
				}
				if stop {
					stopped.Store(true)
				}
			}
		})
	}
	for index := range proofs {
		if stopped.Load() {
			break
		}
		jobs <- index
	}
	close(jobs)
	wg.Wait()
}

// releaseClaims releases each claim through its process's unsubscribe route and confirms its
// marker by a direct get. The first release whose marker its 10-second confirmation does not find
// ends the batch: the releases in flight finish their confirmations and no later release is sent,
// so a listener that leaves no marker reaches the judge's FAIL within one confirmation window
// rather than one window for each role.
func releaseClaims(client *http.Client, url string, js nats.JetStreamContext, proofs []claimEvidence) {
	eachClaim(proofs, func(_ int, proof *claimEvidence) (bool, error) {
		key := proof.Claim.Key
		proof.ReleaseStarted = time.Now().UnixNano()
		topic := contracts.RoleTopicPrefix + key
		var answer listenerwire.UnsubscribeResponse
		err := postJSONRoute(client, url, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{SessionID: proof.Session, Topics: []string{topic}, ClientInstanceID: proof.Instance}, &answer)
		proof.Released = time.Now().UnixNano()
		if err == nil && !slices.Contains(answer.Removed, topic) {
			err = fmt.Errorf("release of %s did not remove its role topic: %v", key, answer.Removed)
		}
		if err != nil {
			return false, err
		}
		proof.Marker, err = directRole(js, key, func(m roleMessage) bool {
			return m.Sequence > proof.Claim.Sequence && (m.Operation == "DEL" || m.Operation == "PURGE")
		})
		proof.MarkerReadEnded = time.Now().UnixNano()
		if err != nil {
			proof.MarkerError = err.Error()
			return true, nil
		}
		return false, nil
	})
}

// replicaWait bounds the wait for every member's copy of the role bucket to apply what a claims
// phase is about to read past. A copy still behind after it is a setup failure, which the claims
// command reports and the scenario reads as INVALID, never a marker the judge reads.
const replicaWait = 30 * time.Second

// awaitReplicas waits for each member's copy of the role bucket's stream to apply through seq.
// Each member's monitoring endpoint reports its local stream state, and the function prints what each copy held.
// A direct get is answered by any copy near enough to current (bus.KeyValue.Get). A listener
// build that decides a release on such a read, rather than on a read of the stream's leader, can
// meet a copy that answers the role unclaimed and delete nothing if a release arrives before every
// copy applies its claim. Once every copy holds the claims, the release finds its claim whichever
// copy answers, so the markers the judge reads are the releases' own on every build.
func awaitReplicas(client *http.Client, monitorURLs []string, seq uint64, what string) error {
	deadline := time.Now().Add(replicaWait)
	applied := make([]uint64, len(monitorURLs))
	for {
		behind := false
		for i, monitorURL := range monitorURLs {
			last, err := testnats.MemberStreamLastSeq(client, monitorURL, "KV_"+bus.RoleClaimBucket)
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
	monitors := flags.String("monitors", "", "comma-separated member monitoring base URLs (http://host:port) for waiting on each role bucket copy")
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
	var monitorURLs []string
	if *monitors != "" {
		monitorURLs = strings.Split(*monitors, ",")
		state, err := readStream(conn, "KV_"+bus.RoleClaimBucket)
		if err != nil {
			return err
		}
		if err := awaitReplicas(client, monitorURLs, state.Info.State.LastSeq, "before the claims"); err != nil {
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
	eachClaim(proofs, func(index int, proof *claimEvidence) (bool, error) {
		key := keyOf(index)
		proof.Session, proof.Instance = sessionID(*set, index), "refill-"+*set
		claim := listenerwire.RoleSetRequest{SessionID: proof.Session, Role: key, ClientInstanceID: proof.Instance}
		var answer listenerwire.RoleSetResponse
		err := postJSONRoute(client, *url, "/v1/roles/set", claim, &answer)
		proof.Claimed = time.Now().UnixNano()
		if err != nil {
			return false, err
		}
		proof.Claim, err = directRole(js, key, func(m roleMessage) bool {
			return m.Operation == "PUT" && m.Claim.HolderSessionID == proof.Session && m.Claim.ClientInstanceID == proof.Instance
		})
		return false, err
	})
	claimed, newest := true, uint64(0)
	for index := range proofs {
		claimed = claimed && proofs[index].Error == ""
		newest = max(newest, proofs[index].Claim.Sequence)
	}
	var waitErr error
	if *release && claimed {
		waitErr = awaitReplicas(client, monitorURLs, newest, "before the releases")
	}
	if *release && claimed && waitErr == nil {
		releaseClaims(client, *url, js, proofs)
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
