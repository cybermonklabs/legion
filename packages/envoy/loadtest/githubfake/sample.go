package githubfake

import (
	"crypto/sha1"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// The endpoint classes the sample holds reads of. Every other endpoint class waits as a
// repository read, the smallest of them.
const (
	checkRunsClass   = "check_runs"
	commitPullsClass = "commit_pulls"
	repositoryClass  = "repository"
	compareClass     = "compare"
	pullRequestClass = "pull_request"
)

// Read is one timed read of GitHub, as curl measured it.
type Read struct {
	// Endpoint is the read's endpoint class: check_runs, commit_pulls, repository, compare or
	// pull_request.
	Endpoint          string  `json:"endpoint"`
	Status            int     `json:"status"`
	TimeStartTransfer float64 `json:"time_starttransfer"`
	// TimeTotal is the whole answer's time in seconds, the delay the fake answers with.
	TimeTotal float64 `json:"time_total"`
	Bytes     int64   `json:"bytes"`
	// CheckRuns is a check-runs read's total_count: the check runs its head has.
	CheckRuns *int `json:"check_runs,omitempty"`
}

// Sample is the latency sample: timed reads of GitHub, and when, from where and by which command
// they were taken. Source names the class of machine, never its host.
type Sample struct {
	CapturedAt time.Time `json:"captured_at"`
	Source     string    `json:"source"`
	Repository string    `json:"repository"`
	Command    string    `json:"command"`
	Reads      []Read    `json:"reads"`
}

//go:embed testdata/github-latency.json
var capturedSample []byte

// DefaultSample is the capture testdata/capture-github-latency.sh wrote to
// testdata/github-latency.json.
func DefaultSample() (*Sample, error) {
	var sample Sample
	if err := json.Unmarshal(capturedSample, &sample); err != nil {
		return nil, fmt.Errorf("githubfake: testdata/github-latency.json: %w", err)
	}
	return &sample, nil
}

// delays are the sample's whole-answer times by endpoint class.
func (s *Sample) delays() map[string][]time.Duration {
	delays := map[string][]time.Duration{}
	for _, read := range s.Reads {
		delays[read.Endpoint] = append(delays[read.Endpoint], time.Duration(read.TimeTotal*float64(time.Second)))
	}
	return delays
}

// checkRunCounts are the check-run counts of the sample's check-runs reads, in its order.
func (s *Sample) checkRunCounts() []int {
	var counts []int
	for _, read := range s.Reads {
		if read.Endpoint == checkRunsClass && read.CheckRuns != nil {
			counts = append(counts, *read.CheckRuns)
		}
	}
	return counts
}

// CheckRunCount is how many check runs the head at sha has: one of the sample's check-run counts,
// drawn with sha as the seed, so the copy's seed of heads and the fake draw the same count for a
// head and a head answers the same runs on each read. A sample with no check-runs read gives 0.
func (s *Sample) CheckRunCount(sha string) int {
	return drawCount(s.checkRunCounts(), sha)
}

// CheckRun is one check run of a head as the fake answers it: its URL is the details_url GitHub
// answers, and Title and Summary its output's.
type CheckRun struct {
	ID                     int64
	Name                   string
	Status, Conclusion     string
	StartedAt, CompletedAt time.Time
	URL                    string
	CheckSuiteID           int64
	AppID                  int64
	AppSlug                string
	Title, Summary         string
}

// HeadCheckRuns are the check runs a fake of this sample answers for the head at sha of
// repository (owner/name), so a seed of the copy of intake's record holds the runs a read of the
// fake finds.
func (s *Sample) HeadCheckRuns(repository, sha string) []CheckRun {
	return headCheckRuns(s.checkRunCounts(), repository, sha)
}

func drawCount(counts []int, sha string) int {
	if len(counts) == 0 {
		return 0
	}
	seed := sha256.Sum256([]byte(sha))
	return counts[binary.BigEndian.Uint64(seed[:8])%uint64(len(counts))]
}

// HeadSHA is the head commit the copy's seed writes for pull request number of repository
// (owner/name): the SHA-1 of "owner/name#number", a whole sha no real commit is likely to have.
// The fake answers the pull request at that head.
func HeadSHA(repository string, number int) string {
	return shaOf(repository + "#" + strconv.Itoa(number))
}

// shaOf is a whole commit sha made of text, for an object the fake names by its path alone.
func shaOf(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}
