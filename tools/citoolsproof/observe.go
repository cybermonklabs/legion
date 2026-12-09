// Package citoolsproof reads the objects and process results used by tool-install proofs.
// Tests own verdicts; the JSON records contain only observations.
package citoolsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ObservationWindow identifies one install, not a whole job. Times are UTC RFC3339Nano
// strings in JSON. A receipt belongs to this window only when its ID and time agree.
type ObservationWindow struct {
	ID        string    `json:"id"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

// SourceReceipt describes a completed transfer or an observed primary refusal.
// URL is required only for a single-source transfer; never put credentials in it.
// A proxy refusal has kind proxy-refusal, status 504 and the primary's host.
type SourceReceipt struct {
	ID         string    `json:"id"`
	WindowID   string    `json:"window_id"`
	Row        string    `json:"row"`
	Source     string    `json:"source"`
	Kind       string    `json:"kind"`
	URL        string    `json:"url"`
	Host       string    `json:"host"`
	Method     string    `json:"method"`
	HTTPStatus int       `json:"http_status"`
	ExitStatus int       `json:"exit_status"`
	Bytes      int64     `json:"bytes"`
	Corrupt    bool      `json:"corrupt"`
	ObservedAt time.Time `json:"observed_at"`
}

// Observation is one case's installed object. Digest and PinnedDigest describe the
// installed file, not its enclosing archive. Archive readers supply the verified
// member's digest. Mode is the numeric Unix permission bits (0755 is JSON 493).
// Each JSON object has every field below, including zero-valued status and mode.
type Observation struct {
	Case          string            `json:"case"`
	Row           string            `json:"row"`
	Architecture  string            `json:"architecture"`
	Caller        string            `json:"caller"`
	Window        ObservationWindow `json:"window"`
	SourceReceipt SourceReceipt     `json:"source_receipt"`
	ExitStatus    int               `json:"exit_status"`
	InstalledPath string            `json:"installed_path"`
	Digest        string            `json:"digest"`
	PinnedDigest  string            `json:"pinned_digest"`
	Mode          uint32            `json:"mode"`
	ChangedAt     time.Time         `json:"changed_at"`
	ObservedAt    time.Time         `json:"observed_at"`
}

var obsDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var obsCaller = regexp.MustCompile(`^(MODULE\.bazel|\.github/(actions/[a-zA-Z0-9_-]+|scripts/[a-zA-Z0-9_.-]+|ci/jobs/tool-fallback(-arm)?\.test\.sh))(:[a-zA-Z0-9_-]+)?$`)

func obsWord(s string) bool    { return s != "" && !strings.ContainsAny(s, " \t\r\n\x00") }
func obsMachine(s string) bool { return s == "x86_64" || s == "aarch64" }
func obsSource(s string) bool {
	switch s {
	case "github-release", "ghcr-mirror", "npm", "pypi", "pulumi-releases", "helm-releases":
		return true
	}
	return false
}
func obsWindow(w ObservationWindow) error {
	if !obsWord(w.ID) || w.StartedAt.IsZero() || w.EndedAt.IsZero() || w.EndedAt.Before(w.StartedAt) {
		return errors.New("missing or reversed observation window")
	}
	return nil
}
func obsReceipt(r SourceReceipt, w ObservationWindow, row string) error {
	if !obsWord(r.ID) || r.Row != row || r.WindowID != w.ID || !obsSource(r.Source) || r.ObservedAt.Before(w.StartedAt) || r.ObservedAt.After(w.EndedAt) {
		return errors.New("receipt does not belong to this row and source window")
	}
	if r.Kind == "transfer" && r.Method == "GET" && r.HTTPStatus == 200 && r.ExitStatus == 0 && r.Bytes > 0 && !r.Corrupt {
		return nil
	}
	if r.Kind == "proxy-refusal" && r.HTTPStatus == 504 && r.Host != "" && (r.Method == "CONNECT" || r.Method == "GET") && !r.Corrupt {
		return nil
	}
	return errors.New("receipt is not a successful transfer or a primary refusal")
}
func obsValidate(o Observation) error {
	if !obsWord(o.Case) || !obsWord(o.Row) || !obsMachine(o.Architecture) || !obsCaller.MatchString(o.Caller) || !filepath.IsAbs(o.InstalledPath) || strings.ContainsRune(o.InstalledPath, '\x00') || !obsDigest.MatchString(o.Digest) || !obsDigest.MatchString(o.PinnedDigest) || o.Mode > 0o7777 || o.ExitStatus < 0 || o.ExitStatus > 255 || o.ChangedAt.IsZero() || o.ObservedAt.IsZero() {
		return errors.New("malformed installed-object observation")
	}
	if err := obsWindow(o.Window); err != nil {
		return err
	}
	if o.ObservedAt.Before(o.Window.StartedAt) {
		return errors.New("object reading predates its window")
	}
	return obsReceipt(o.SourceReceipt, o.Window, o.Row)
}

// WriteObservations validates the complete batch before writing JSON Lines. It
// neither invents process success nor reads a file; ObserveInstall does the latter.
func WriteObservations(w io.Writer, observations []Observation) error {
	seen := make(map[string]bool, len(observations))
	for _, o := range observations {
		if err := obsValidate(o); err != nil {
			return err
		}
		key := obsObservationKey(o)
		if seen[key] {
			return fmt.Errorf("duplicate observation %s", key)
		}
		seen[key] = true
	}
	enc := json.NewEncoder(w)
	for _, o := range observations {
		if err := enc.Encode(o); err != nil {
			return err
		}
	}
	return nil
}
func obsObservationKey(o Observation) string {
	return o.Case + "\x00" + o.Row + "\x00" + o.Architecture + "\x00" + o.Caller + "\x00" + o.SourceReceipt.Source
}

// obsJSONShape rejects duplicate exact-case keys and null facts recursively.
// obsRequired separately checks exact field names and required-field presence.
func obsJSONShape(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("null observation fact")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			if seen[name] {
				return fmt.Errorf("duplicate JSON field %q", name)
			}
			seen[name] = true
			if err := obsJSONShape(d); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	case '[':
		for d.More() {
			if err := obsJSONShape(d); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	}
	return errors.New("unexpected JSON delimiter")
}
func obsRequired(data []byte, fields string) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	required := strings.Fields(fields)
	for _, field := range required {
		if _, ok := object[field]; !ok {
			return fmt.Errorf("missing JSON field %s", field)
		}
	}
	if len(object) != len(required) {
		return errors.New("unknown JSON field")
	}
	return nil
}
func obsDecodeObservation(data []byte) (Observation, error) {
	var o Observation
	if err := obsJSONShape(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return o, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&o); err != nil {
		return o, err
	}
	if err := obsRequired(data, "case row architecture caller window source_receipt exit_status installed_path digest pinned_digest mode changed_at observed_at"); err != nil {
		return o, err
	}
	var nested map[string]json.RawMessage
	_ = json.Unmarshal(data, &nested)
	if err := obsRequired(nested["window"], "id started_at ended_at"); err != nil {
		return o, err
	}
	if err := obsRequired(nested["source_receipt"], "id window_id row source kind url host method http_status exit_status bytes corrupt observed_at"); err != nil {
		return o, err
	}
	return o, obsValidate(o)
}

// ReadObservations reads JSON objects separated by whitespace. It refuses unknown
// fields, duplicate identities and records outside this inventory or machine.
// Failed process facts remain readable.
func ReadObservations(r io.Reader, inventory Inventory, machine string) ([]Observation, error) {
	tuples, err := RequiredTuples(inventory, machine)
	if err != nil {
		return nil, err
	}
	wanted := make(map[Tuple]bool, len(tuples))
	for _, tuple := range tuples {
		wanted[tuple] = true
	}
	var observations []Observation
	seen := map[string]bool{}
	decoder := json.NewDecoder(r)
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			if err == io.EOF {
				return observations, nil
			}
			return observations, err
		}
		o, err := obsDecodeObservation(raw)
		if err != nil {
			return observations, err
		}
		if !wanted[o.Tuple()] {
			return observations, fmt.Errorf("wrong inventory tuple: %+v", o.Tuple())
		}
		key := obsObservationKey(o)
		if seen[key] {
			return observations, fmt.Errorf("duplicate observation %s", key)
		}
		seen[key] = true
		observations = append(observations, o)
	}
}

// Tuple returns the consumer identity independently of the observed source.
func (o Observation) Tuple() Tuple { return Tuple{o.Row, o.Architecture, o.Caller} }
