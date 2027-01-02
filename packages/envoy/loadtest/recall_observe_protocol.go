package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	recallObserveToken        = regexp.MustCompile(`^[a-z][a-z0-9_]{0,159}$`)
	recallObserveUnitID       = regexp.MustCompile(`^(connections|readiness|owner_read|document_selection|document_author_sample|document_author_grouped_reference|document_author_(every|one)_(0[1-9]|1[0-9]|20)|(issue|ask|message|document|comment)_(catalog_slices|pick_queries|ordinary_filter_sample)|(issue|ask|message|document|comment)_slice_[0-9]{4,19}_(copies|distinct_(status|author|written)|selected_models))$`)
	recallObserveCountName    = regexp.MustCompile(`^(rows|passing|distinct_models|selected_query_models|logical_search_prerequisites|model_[0-9]{2}_(queries|windows))$`)
	recallObserveArtifactPath = regexp.MustCompile(`^(source|executable|outcome|output)/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	recallObserveReason       = regexp.MustCompile(`^(|deadline|canceled|read_failed|twenty_query_set_missing|eligible_document_slice_missing_or_unknown|ordinary_author_sample_missing|document_slice_author_sample_or_twenty_queries_missing|forty_prerequisites_unavailable|forty_complete_prerequisites_missing|[0-9A-Z]{5}|production_search_(deadline|canceled|read_failed|[0-9A-Z]{5}))$`)
)

type recallObserveUnit struct {
	ID           string            `json:"id"`
	Phase        string            `json:"phase"`
	Rank         int64             `json:"rank"`
	State        string            `json:"state"`
	Seconds      float64           `json:"seconds"`
	Reason       string            `json:"reason,omitempty"`
	Counts       map[string]*int64 `json:"counts"`
	CountMeaning string            `json:"rows_meaning,omitempty"`
}

type recallObserveReach struct {
	Kind     string `json:"kind"`
	Rank     int64  `json:"rank"`
	State    int64  `json:"state"`
	Estimate int64  `json:"catalog_estimate_or_capped_count"`
}

type recallObserveProtocol struct {
	Units        map[string]*recallObserveUnit `json:"units"`
	Reach        []recallObserveReach          `json:"reach,omitempty"`
	Outcome      string                        `json:"outcome"`
	RefusedInput string                        `json:"refused_input,omitempty"`
	Seconds      *float64                      `json:"wall_seconds"`
	Lines        []string                      `json:"-"`
}

func observeInteger(s string) (int64, error) {
	value, err := strconv.ParseInt(s, 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("invalid observation count")
	}
	return value, nil
}

func observeSeconds(s string) (float64, error) {
	value, err := strconv.ParseFloat(s, 64)
	if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, errors.New("invalid observation seconds")
	}
	return value, nil
}

func parseRecallObserveProtocol(input io.Reader, version string, exit *int) (recallObserveProtocol, error) {
	p := recallObserveProtocol{Units: map[string]*recallObserveUnit{}}
	reader := bufio.NewReaderSize(input, 4097)
	summary, end, refused := 0, 0, 0
	for {
		line, err := reader.ReadSlice('\n')
		oversized := err == bufio.ErrBufferFull
		protocol := bytes.HasPrefix(line, []byte("O|")) || bytes.HasPrefix(line, []byte("V|")) || bytes.HasPrefix(line, []byte("E|")) || bytes.HasPrefix(line, []byte("REFUSED|"))
		if oversized {
			if protocol {
				return p, errors.New("observation protocol line exceeds 4096 bytes")
			}
			for err == bufio.ErrBufferFull {
				_, err = reader.ReadSlice('\n')
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return p, err
			}
			continue
		}
		if len(line) == 0 && err == io.EOF {
			break
		}
		if err != nil && err != io.EOF {
			return p, err
		}
		text := strings.TrimSuffix(string(line), "\n")
		fields := strings.Split(text, "|")
		if strings.HasPrefix(text, "V|") || strings.HasPrefix(text, "E|") {
			return p, errors.New("qualifying protocol is not an observation")
		}
		if strings.HasPrefix(text, "REFUSED|") {
			if len(fields) != 3 || fields[1] != "input" || !validRecallObserveRefusal(fields[2]) {
				return p, errors.New("invalid observation refusal")
			}
			refused++
			p.RefusedInput = fields[2]
		} else if strings.HasPrefix(text, "O|") {
			if end > 0 || len(text) > 4096 {
				return p, errors.New("observation protocol follows its end or exceeds its line bound")
			}
			invalid := false
			switch fields[1] {
			case "unit":
				if len(fields) != 12 || !recallObserveUnitID.MatchString(fields[2]) || !observationOneOf(fields[3], "setup", "inventory", "search", "reference") || fields[4] != "rank" || fields[6] != "state" || fields[8] != "seconds" || fields[10] != "reason" || !recallObserveReason.MatchString(fields[11]) {
					invalid = true
					break
				}
				rank, re := observeInteger(fields[5])
				seconds, se := observeSeconds(fields[9])
				state := fields[7]
				if re != nil || se != nil || p.Units[fields[2]] != nil || !observationOneOf(state, "completed", "incomplete", "refused", "unstarted", "unavailable") {
					invalid = true
					break
				}
				unit := &recallObserveUnit{ID: fields[2], Phase: fields[3], Rank: rank, State: state, Seconds: seconds, Reason: fields[11], Counts: map[string]*int64{}}
				if strings.HasSuffix(unit.ID, "_ordinary_filter_sample") {
					unit.CountMeaning = "selected_filter_cases"
				}
				p.Units[unit.ID] = unit
			case "count":
				if len(fields) != 5 || p.Units[fields[2]] == nil || !recallObserveCountName.MatchString(fields[3]) {
					invalid = true
					break
				}
				unit := p.Units[fields[2]]
				if _, ok := unit.Counts[fields[3]]; ok {
					invalid = true
					break
				}
				var count *int64
				if fields[4] != "unknown" {
					value, e := observeInteger(fields[4])
					if e != nil {
						invalid = true
						break
					}
					count = &value
				}
				unit.Counts[fields[3]] = count
			case "reach":
				if len(fields) != 9 || !observationOneOf(fields[2], "issue", "ask", "message", "document", "comment") || fields[3] != "rank" || fields[5] != "state" || fields[7] != "catalog_estimate_or_capped_count" {
					invalid = true
					break
				}
				rank, re := observeInteger(fields[4])
				state, se := observeInteger(fields[6])
				estimate, ee := observeInteger(fields[8])
				if re != nil || se != nil || ee != nil || rank == 0 {
					invalid = true
					break
				}
				p.Reach = append(p.Reach, recallObserveReach{fields[2], rank, state, estimate})
			case "summary":
				if len(fields) != 6 || fields[3] != "measurement_only" || fields[4] != "version" || fields[5] != version || !observationOneOf(fields[2], "manifest_finished", "manifest_finished_with_unavailable_units", "incomplete") {
					invalid = true
					break
				}
				summary++
				p.Outcome = fields[2]
			case "end":
				if len(fields) != 8 || fields[2] != "wall_seconds" || fields[4] != "exit" || fields[6] != "version" || fields[7] != version {
					invalid = true
					break
				}
				seconds, se := observeSeconds(fields[3])
				code, ce := observeInteger(fields[5])
				if se != nil || ce != nil || exit == nil || int64(*exit) != code || !observationOneOf(fields[5], "0", "5") {
					invalid = true
					break
				}
				end++
				p.Seconds = &seconds
			default:
				invalid = true
			}
			if invalid {
				return p, errors.New("invalid observation public protocol")
			}
			p.Lines = append(p.Lines, text)
		}
		if err == io.EOF {
			break
		}
	}
	if exit != nil && *exit == 3 && refused == 1 && len(p.Lines) == 0 {
		p.Outcome = "input_refused"
		return p, nil
	}
	if exit != nil && *exit == 2 && refused == 0 && len(p.Lines) == 0 {
		p.Outcome = "setup_failed"
		return p, nil
	}
	if exit == nil || *exit != 0 && end == 0 {
		if refused != 0 || summary > 1 {
			return p, errors.New("inconsistent incomplete observation")
		}
		p.Outcome = "incomplete"
		return p, nil
	}
	if refused != 0 || summary != 1 || end != 1 || len(p.Units) == 0 {
		return p, errors.New("observation has no single complete summary and end")
	}
	incomplete, unavailable := false, false
	for _, unit := range p.Units {
		incomplete = incomplete || observationOneOf(unit.State, "incomplete", "refused", "unstarted")
		unavailable = unavailable || unit.State == "unavailable"
	}
	if *exit == 0 && (incomplete || p.Outcome == "incomplete") || p.Outcome == "manifest_finished" && unavailable {
		return p, errors.New("observation outcome contradicts its units or actual exit")
	}
	if *exit == 5 {
		p.Outcome = "incomplete"
	}
	return p, nil
}

func observationOneOf(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

func validRecallObserveRefusal(name string) bool {
	if !strings.HasPrefix(name, "CB_RECALL_") {
		return false
	}
	key := strings.TrimPrefix(name, "CB_RECALL_")
	if observationOneOf(key, "COPY_DSN", "COPY_HOST", "PROD_ADDRESS", "HEAD_SHA", "MAIN_SHA", "COPY_MULTIPLE", "NEIGHBOUR_PREFIX", "INSTANCE_PREFIX", "FROZEN_AT", "SESSIONS", "WORKERS", "FILTER_SHARE", "RAISE_GUARD", "OUT", "FILES", "BINARY_SHA256", "OBSERVATION_CACHE", "OBSERVATION_ATTEMPT", "OBSERVE_DEADLINE") {
		return true
	}
	for _, constant := range campaignCheckNames() {
		if key == strings.ToUpper(constant) {
			return true
		}
	}
	return false
}

type recallObserveBackend struct {
	Attempt      string    `json:"attempt"`
	Role         string    `json:"role"`
	Instance     string    `json:"instance"`
	Database     string    `json:"database"`
	Address      string    `json:"address"`
	PID          uint32    `json:"pid"`
	BackendStart time.Time `json:"backend_start"`
	Application  string    `json:"application"`
	User         string    `json:"user"`
}

func (b recallObserveBackend) complete(r recallObserveRequest) bool {
	return b.Attempt == r.Attempt && b.Instance == r.Instance.Name && b.Database == "dispatch" && b.Address == r.Instance.Address && b.PID > 0 && !b.BackendStart.IsZero() && b.User != "" && strings.HasPrefix(b.Application, "a56-observe:") && b.Role != ""
}

func (b recallObserveBackend) same(other recallObserveBackend) bool {
	return b.PID == other.PID && b.BackendStart.Equal(other.BackendStart) && b.Database == other.Database && b.User == other.User && b.Application == other.Application
}

type recallObserveIdentity struct {
	Schema          string            `json:"schema"`
	Mode            string            `json:"mode"`
	Attempt         string            `json:"attempt"`
	Head            string            `json:"head"`
	Main            string            `json:"main"`
	Version         string            `json:"version"`
	Hashes          map[string]string `json:"hashes"`
	BinarySHA256    string            `json:"binary_sha256"`
	Multiple        string            `json:"multiple"`
	WorkSeconds     float64           `json:"work_seconds"`
	Cache           string            `json:"cache_state"`
	PrepareComplete bool              `json:"prepare_complete"`
}

func readRecallObserveEvidence(path string, r recallObserveRequest) ([]recallObserveBackend, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return decodeRecallObserveEvidence(file, r)
}

func decodeRecallObserveEvidence(reader io.Reader, r recallObserveRequest) ([]recallObserveBackend, error) {
	decoder := json.NewDecoder(reader)
	first := true
	backends := []recallObserveBackend{}
	pending := map[string]int{}
	for {
		var row struct {
			Kind  string          `json:"kind"`
			Value json.RawMessage `json:"value"`
		}
		if err := decoder.Decode(&row); err == io.EOF {
			break
		} else if err != nil {
			return backends, errors.New("truncated private observation evidence")
		}
		if !strings.HasPrefix(row.Kind, "observation_") {
			return backends, errors.New("qualifying evidence is not observation evidence")
		}
		if first {
			var identity recallObserveIdentity
			if row.Kind != "observation_identity" || json.Unmarshal(row.Value, &identity) != nil || identity.Schema != "a56-observation-v1" || identity.Mode != "measurement_only" || identity.Attempt != r.Attempt || identity.Head != r.Head || identity.Main != r.Main || identity.Version != r.ContentVersion || identity.BinarySHA256 != r.BinarySHA256 || identity.PrepareComplete {
				return backends, errors.New("private observation identity differs")
			}
			multiple, err := strconv.ParseFloat(identity.Multiple, 64)
			if err != nil || multiple != 10 || recallVersionHash(identity.Hashes) != r.FileVersion {
				return backends, errors.New("private observation source map or multiple differs")
			}
			if identity.Cache != r.Cache || identity.WorkSeconds != time.Duration(r.Bounds.Work).Seconds() {
				return backends, errors.New("private observation cache assertion or work duration differs")
			}
			first = false
		}
		switch row.Kind {
		case "observation_connection_opened":
			var opened struct {
				Backend recallObserveBackend `json:"backend"`
				Status  string               `json:"guard_and_backend_identity"`
			}
			if json.Unmarshal(row.Value, &opened) != nil || opened.Status != "pending" || opened.Backend.Attempt != r.Attempt {
				return backends, errors.New("invalid pending backend identity")
			}
			key := fmt.Sprintf("%d/%s", opened.Backend.PID, opened.Backend.Application)
			pending[key] = len(backends)
			backends = append(backends, opened.Backend)
		case "observation_backend_identity":
			var backend recallObserveBackend
			if json.Unmarshal(row.Value, &backend) != nil || !backend.complete(r) {
				return backends, errors.New("invalid observation backend identity")
			}
			key := fmt.Sprintf("%d/%s", backend.PID, backend.Application)
			if index, ok := pending[key]; ok {
				backends[index] = backend
				delete(pending, key)
			} else {
				backends = append(backends, backend)
			}
		}
	}
	if first {
		return backends, errors.New("observation evidence has no identity")
	}
	return backends, nil
}

func verifyRecallObserveFiles(dst string, files []recallCollectedFile) error {
	rootInfo, err := os.Lstat(dst)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("observation staging directory is invalid or a symlink")
	}
	seen := map[string]bool{}
	for _, file := range files {
		if !recallObserveArtifactPath.MatchString(file.Name) || strings.Contains(file.Name, "..") || seen[file.Name] || file.Bytes < 0 || !recallArtifactHash.MatchString(file.SHA256) {
			return errors.New("invalid observation collection inventory")
		}
		seen[file.Name] = true
		dir, base, ok := strings.Cut(file.Name, "/")
		if !ok || base == "." || base == ".." {
			return errors.New("invalid observation artifact path")
		}
		parent := filepath.Join(dst, dir)
		parentInfo, err := os.Lstat(parent)
		if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
			return errors.New("observation artifact parent is not a real directory")
		}
		path := filepath.Join(parent, base)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("observation artifact is not a regular retained file")
		}
		digest, err := sha256File(path)
		if err != nil || info.Size() != file.Bytes || digest != file.SHA256 {
			return errors.New("observation artifact source and destination byte count or digest mismatch")
		}
	}
	return nil
}
