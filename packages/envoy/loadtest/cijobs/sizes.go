package cijobs

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// OctokitCommit pins GitHub's example payloads that P13 rebuilds each body from.
const OctokitCommit = "aa80c24a3f55354465b8b1438d33dd5602956d0d"

//go:embed testdata/captured/octokit/workflow_job/*.json testdata/captured/octokit/workflow_run/*.json testdata/captured/octokit/check_run/*.json
var octokitPayloads embed.FS

type payloadTemplate struct {
	path    string
	derived bool
	// fixed is the encoded template without the event object, with and without its repository;
	// whole is the example's own encoded length.
	fixed, fixedWithRepository, whole int
}

var templateFiles = map[string]struct {
	file, action string
	derived      bool
}{
	"workflow_job.queued":            {"workflow_job/queued.payload.json", "", false},
	"workflow_job.waiting":           {"workflow_job/waiting.payload.json", "", false},
	"workflow_job.in_progress":       {"workflow_job/in_progress.payload.json", "", false},
	"workflow_job.completed":         {"workflow_job/completed.success.with-organization.payload.json", "", false},
	"workflow_job.completed.failure": {"workflow_job/completed.failure.with-organization.payload.json", "", false},
	"workflow_run.requested":         {"workflow_run/requested.payload.json", "", false},
	"workflow_run.in_progress":       {"workflow_run/requested.payload.json", "in_progress", true},
	"workflow_run.completed":         {"workflow_run/completed.payload.json", "", false},
	"check_run.created":              {"check_run/created.payload.json", "", false},
	"check_run.completed":            {"check_run/completed.payload.json", "", false},
}

func compactJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

var payloadTemplates = sync.OnceValues(func() (map[string]payloadTemplate, error) {
	out := map[string]payloadTemplate{}
	for name, spec := range templateFiles {
		raw, err := octokitPayloads.ReadFile("testdata/captured/octokit/" + spec.file)
		if err != nil {
			return nil, err
		}
		var members map[string]json.RawMessage
		if err = json.Unmarshal(raw, &members); err != nil {
			return nil, fmt.Errorf("%s: %w", spec.file, err)
		}
		if spec.action != "" {
			members["action"], _ = json.Marshal(spec.action)
		}
		event, _, _ := strings.Cut(name, ".")
		if _, ok := members[event]; !ok {
			return nil, fmt.Errorf("%s holds no %s object", spec.file, event)
		}
		whole, err := compactJSON(members)
		if err != nil {
			return nil, err
		}
		delete(members, event)
		with, err := compactJSON(members)
		if err != nil {
			return nil, err
		}
		delete(members, "repository")
		without, err := compactJSON(members)
		if err != nil {
			return nil, err
		}
		out[name] = payloadTemplate{path: "payload-examples/api.github.com/" + spec.file, derived: spec.derived, fixed: len(without), fixedWithRepository: len(with), whole: len(whole)}
	}
	return out, nil
})

// memberBytes is what one more member adds to a non-empty encoded object: a comma, the quoted
// key, a colon and the value.
func memberBytes(key string, value int) int { return 1 + len(strconv.Quote(key)) + 1 + value }

// compactLen is the length of a JSON value as GitHub sends it, without insignificant space.
func compactLen(raw json.RawMessage, scratch *bytes.Buffer) (int, error) {
	scratch.Reset()
	if err := json.Compact(scratch, raw); err != nil {
		return 0, err
	}
	return scratch.Len(), nil
}

// recordSizes are the encoded lengths of a collected record with and without its steps.
type recordSizes struct{ withSteps, withoutSteps int }

func jobRecordSizes(raw json.RawMessage, scratch *bytes.Buffer) (recordSizes, error) {
	whole, err := compactLen(raw, scratch)
	if err != nil {
		return recordSizes{}, err
	}
	var members map[string]json.RawMessage
	if err = json.Unmarshal(raw, &members); err != nil {
		return recordSizes{}, err
	}
	steps, ok := members["steps"]
	if !ok {
		return recordSizes{whole, whole}, nil
	}
	n, err := compactLen(steps, scratch)
	if err != nil {
		return recordSizes{}, err
	}
	without := whole - len(`"steps":`) - n
	if len(members) > 1 {
		without--
	}
	return recordSizes{withSteps: whole, withoutSteps: without}, nil
}

// payloadSize is P13's rebuilt body: the pinned example of the event and action, with its event
// object replaced by the collected record and its repository by the run list's repository.
// repository 0 keeps the example's own repository object (no run list names the repository).
func payloadSize(axis string, record, repository int) (int, error) {
	templates, err := payloadTemplates()
	if err != nil {
		return 0, err
	}
	t, ok := templates[axis]
	if !ok {
		return 0, fmt.Errorf("no payload template for %s", axis)
	}
	event, _, _ := strings.Cut(axis, ".")
	if repository == 0 {
		return t.fixedWithRepository + memberBytes(event, record), nil
	}
	return t.fixed + memberBytes(event, record) + memberBytes("repository", repository), nil
}

type sizeSample struct{ body, stored []int }

func (s *sizeSample) add(body, overhead int) {
	s.body = append(s.body, body)
	s.stored = append(s.stored, body+overhead)
}

func sizeTriple(values []int) SizeTriple {
	out := SizeTriple{N: len(values)}
	if len(values) == 0 {
		return out
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	total := 0.0
	for _, v := range sorted {
		total += float64(v)
	}
	out.Mean = new(total / float64(len(sorted)))
	out.P50 = new(NearestRank(sorted, 50))
	out.P99 = new(NearestRank(sorted, 99))
	out.Max = new(sorted[len(sorted)-1])
	return out
}

// storedHeaderBytes is the JetStream header block that carries a delivery GUID as the
// message id: "NATS/1.0\r\nNats-Msg-Id: " + a 36-character GUID + "\r\n\r\n".
const storedHeaderBytes = 10 + 13 + 36 + 4

// StoredBasis says what the first inventory's stored size is and is not.
const StoredBasis = "MODEL from INFRA-8063's contract: the rebuilt body, the subject notifications.ci.<owner>.<repo>.<kind> and a header block that carries the delivery GUID as Nats-Msg-Id. The CI-lane envelope's own fields and JetStream's per-message record are not in it until the stored bytes are measured on the CI stream."

// ciSubject is INFRA-8063's CI-lane subject for one repository and kind.
func ciSubject(repo, kind string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return "", errors.New("the repository is not owner/name")
	}
	return "notifications.ci." + owner + "." + name + "." + kind, nil
}

func templateFor(axis string) (payloadTemplate, error) {
	templates, err := payloadTemplates()
	if err != nil {
		return payloadTemplate{}, err
	}
	t, ok := templates[axis]
	if !ok {
		return t, fmt.Errorf("no payload template for %s", axis)
	}
	return t, nil
}
