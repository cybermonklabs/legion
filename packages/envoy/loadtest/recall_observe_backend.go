package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type recallObservePrivateBackend struct {
	Backend   recallObserveBackend `json:"backend"`
	State     string               `json:"state"`
	Cancel    bool                 `json:"cancel"`
	Terminate bool                 `json:"terminate"`
}

type recallObserveMonitor struct {
	Schema       string                        `json:"schema"`
	Attempt      string                        `json:"attempt"`
	ClaimUID     string                        `json:"claim_uid"`
	Backends     []recallObservePrivateBackend `json:"backends"`
	Summary      recallObserveBackendReceipt   `json:"summary"`
	StartedAt    time.Time                     `json:"started_at"`
	EndedAt      time.Time                     `json:"ended_at"`
	LimitSeconds float64                       `json:"limit_seconds"`
}

type recallObserveWriterIdentity struct {
	Schema        string `json:"schema"`
	Attempt       string `json:"attempt"`
	ClaimUID      string `json:"claim_uid"`
	PodUID        string `json:"pod_uid"`
	RequestSHA256 string `json:"request_sha256"`
}

type recallObserveActivity interface {
	activity(context.Context, recallObserveRequest, recallObserveBackend) (*recallObserveBackend, error)
	signal(context.Context, recallObserveRequest, recallObserveBackend, bool) (bool, error)
}

type writerRecallObserveActivity struct{}

func observeSQLString(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func recallObserveGuardSQL(r recallObserveRequest) string {
	return `begin; set local statement_timeout='5000ms'; do $guard$ begin
if (select inet_server_addr() = ` + observeSQLString(r.Instance.Address) + `::inet and inet_server_addr() <> ` + observeSQLString(r.ProductionAddress) + `::inet and current_database()='dispatch'
and (select count(*)=1 and min(instance)=` + observeSQLString(r.Instance.Name) + ` from copy_scratch.marker)
and left(` + observeSQLString(r.Instance.Name) + `,length(` + observeSQLString(r.InstancePrefix) + `))=` + observeSQLString(r.InstancePrefix) + `
and not exists(select 1 from pg_database where datname not in ('dispatch','dispatch_rank','postgres','template0','template1','cloudsqladmin') and left(datname,length(` + observeSQLString(r.NeighbourPrefix) + `))<>` + observeSQLString(r.NeighbourPrefix) + `)) is not true then raise exception 'scratch observation target refused'; end if; end $guard$;
`
}

func recallObserveBackendPredicate(b recallObserveBackend) string {
	return fmt.Sprintf("pid=%d and backend_start=%s::timestamptz and datname=%s and usename=%s and application_name=%s", b.PID, observeSQLString(b.BackendStart.UTC().Format(time.RFC3339Nano)), observeSQLString(b.Database), observeSQLString(b.User), observeSQLString(b.Application))
}

func writerRecallObserveSQL(ctx context.Context, sql string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1")
	cmd.Stdin = strings.NewReader(sql)
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return nil, errors.New("guarded scratch activity operation refused")
	}
	return bytes.TrimSpace(output.Bytes()), nil
}

func (writerRecallObserveActivity) activity(ctx context.Context, r recallObserveRequest, b recallObserveBackend) (*recallObserveBackend, error) {
	if !b.complete(r) {
		return nil, errors.New("pending backend identity cannot be read as terminal")
	}
	sql := recallObserveGuardSQL(r) + fmt.Sprintf("select json_build_object('pid',pid,'backend_start',backend_start,'database',datname,'user',usename,'application',application_name) from pg_stat_activity where pid=%d; commit;", b.PID)
	data, err := writerRecallObserveSQL(ctx, sql)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var live recallObserveBackend
	if json.Unmarshal(data, &live) != nil || live.PID == 0 || live.BackendStart.IsZero() || live.Database == "" || live.User == "" || live.Application == "" {
		return nil, errors.New("unreadable scratch activity identity")
	}
	return &live, nil
}

func (writerRecallObserveActivity) signal(ctx context.Context, r recallObserveRequest, b recallObserveBackend, terminate bool) (bool, error) {
	if !b.complete(r) {
		return false, errors.New("pending backend receives no signal")
	}
	function := "pg_cancel_backend"
	if terminate {
		function = "pg_terminate_backend"
	}
	data, err := writerRecallObserveSQL(ctx, recallObserveGuardSQL(r)+"select "+function+"(pid) from pg_stat_activity where "+recallObserveBackendPredicate(b)+"; commit;")
	return string(data) == "t", err
}

func verifyRecallObserveWriterPrecondition(requestPath, private string) error {
	if requestPath != "/etc/recall/observe.request" || private != "/work/recall-private" {
		return errRecallCustody
	}
	if syscall.Access("/etc/recall", 2) == nil {
		return errRecallCustody
	}
	podUID, claimUID := os.Getenv("OBS_POD_UID"), os.Getenv("OBS_CLAIM_UID")
	if podUID == "" || claimUID == "" {
		return errRecallCustody
	}
	var r recallObserveRequest
	requestBytes, err := readRecallDispositionJSON(requestPath, &r)
	if err != nil || r.Schema != "recall-observe-request-v1" || r.ClaimUID == "" || r.ClaimUID != claimUID {
		return errRecallCustody
	}
	var writer recallObserveWriterIdentity
	if _, err := readRecallDispositionJSON(filepath.Join(private, "outcome/writer-identity.json"), &writer); err != nil {
		return errRecallCustody
	}
	if writer.Schema != "recall-observation-writer-v1" || writer.Attempt != r.Attempt || writer.ClaimUID != r.ClaimUID || writer.PodUID != podUID || writer.RequestSHA256 != recallDispositionSHA256(requestBytes) {
		return errRecallCustody
	}
	return nil
}

func runRecallObserveWriterBackend(ctx context.Context, requestPath, private string) error {
	if err := verifyRecallObserveWriterPrecondition(requestPath, private); err != nil {
		return err
	}
	return recallObserveWriterBackend(ctx, requestPath, private, writerRecallObserveActivity{})
}

func recallObserveWriterBackend(ctx context.Context, requestPath, private string, activity recallObserveActivity) error {
	var r recallObserveRequest
	if _, err := readRecallDispositionJSON(requestPath, &r); err != nil {
		return errors.New("writer observation request unreadable")
	}
	if r.Schema != "recall-observe-request-v1" || r.ClaimUID == "" || !filepath.IsAbs(private) {
		return errors.New("writer backend confirmation requires its bound request and private mount")
	}
	limit := time.Duration(r.Bounds.BackendConfirmation)
	if limit <= 0 || limit > time.Hour {
		return errors.New("writer backend confirmation has no finite bound")
	}
	ctx, cancel := recallObserveBounded(ctx, r, limit)
	defer cancel()
	monitor := recallObserveMonitor{Schema: "recall-observation-monitor-v1", Attempt: r.Attempt, ClaimUID: r.ClaimUID, StartedAt: time.Now().UTC(), LimitSeconds: limit.Seconds(), Summary: recallObserveBackendReceipt{Schema: "recall-observation-backends-v1", Attempt: r.Attempt, Unknown: 1}}
	backends, err := readRecallObserveEvidence(filepath.Join(private, "output/evidence.jsonl"), r)
	if err == nil {
		monitor.Summary.Unknown = 0
		for _, backend := range backends {
			receipt := recallObservePrivateBackend{Backend: backend, State: "unknown"}
			if backend.complete(r) {
				for step := range 3 {
					live, readErr := activity.activity(ctx, r, backend)
					if readErr != nil {
						break
					}
					if live == nil {
						receipt.State = "terminal"
						break
					}
					if !backend.same(*live) || step == 2 {
						break
					}
					live, readErr = activity.activity(ctx, r, backend)
					if readErr != nil {
						break
					}
					if live == nil {
						receipt.State = "terminal"
						break
					}
					if !backend.same(*live) {
						break
					}
					sent, signalErr := activity.signal(ctx, r, backend, step == 1)
					if signalErr != nil || !sent {
						break
					}
					if step == 0 {
						receipt.Cancel = true
					} else {
						receipt.Terminate = true
					}
					timer := time.NewTimer(time.Second)
					select {
					case <-ctx.Done():
						timer.Stop()
					case <-timer.C:
					}
				}
			}
			monitor.Backends = append(monitor.Backends, receipt)
			if receipt.State == "terminal" {
				monitor.Summary.Terminal++
			} else {
				monitor.Summary.Unknown++
			}
		}
	} else if _, statErr := os.Lstat(filepath.Join(private, "output/evidence.jsonl")); os.IsNotExist(statErr) {
		data, readErr := os.ReadFile(filepath.Join(private, "outcome/exit"))
		if readErr == nil {
			text := strings.TrimSpace(string(data))
			if text == "3" || text == "2" {
				stdout, openErr := os.Open(filepath.Join(private, "outcome/stdout"))
				if openErr == nil {
					code := 3
					if text == "2" {
						code = 2
					}
					_, parseErr := parseRecallObserveProtocol(stdout, r.ContentVersion, &code)
					_ = stdout.Close()
					if parseErr == nil {
						monitor.Summary.Unknown = 0
					}
				}
			}
		}
	}
	monitor.EndedAt = time.Now().UTC()
	monitor.Summary.ConfirmedAt = monitor.EndedAt
	if err := writeRecallDispositionJSON(filepath.Join(private, "outcome/monitor.json"), monitor); err != nil {
		return errors.New("writer backend receipt persistence failed")
	}
	if monitor.Summary.Unknown != 0 {
		return exitStatusError{5, errors.New("writer backends unknown or running; retain host hold")}
	}
	return nil
}

func sameRecallObserveBackendRecord(a, b recallObserveBackend) bool {
	return a.Attempt == b.Attempt && a.Role == b.Role && a.Instance == b.Instance && a.Database == b.Database && a.Address == b.Address && a.PID == b.PID && a.BackendStart.Equal(b.BackendStart) && a.Application == b.Application && a.User == b.User
}

func recallObserveMonitorFromCollection(dir string, r recallObserveRequest, evidenceBackends []recallObserveBackend, evidencePresent bool) (recallObserveBackendReceipt, error) {
	var monitor recallObserveMonitor
	file, err := os.Open(filepath.Join(dir, "outcome/monitor.json"))
	if err != nil {
		return recallObserveBackendReceipt{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil || decodeRecallDispositionJSON(data, &monitor) != nil || monitor.Schema != "recall-observation-monitor-v1" || monitor.Attempt != r.Attempt || monitor.ClaimUID != r.ClaimUID || monitor.Summary.Schema != "recall-observation-backends-v1" || monitor.Summary.Attempt != r.Attempt || monitor.Summary.Unknown < 0 || monitor.Summary.Terminal < 0 || monitor.EndedAt.Before(monitor.StartedAt) || monitor.StartedAt.IsZero() || monitor.EndedAt.IsZero() {
		return recallObserveBackendReceipt{}, errors.New("invalid retained writer backend receipt")
	}
	if evidencePresent {
		if len(monitor.Backends) != len(evidenceBackends) {
			return recallObserveBackendReceipt{}, errors.New("retained backend receipt omits or alters private evidence identities")
		}
		for i, expected := range evidenceBackends {
			if !sameRecallObserveBackendRecord(monitor.Backends[i].Backend, expected) {
				return recallObserveBackendReceipt{}, errors.New("retained backend receipt differs from private evidence identity")
			}
		}
	} else if len(monitor.Backends) != 0 {
		return recallObserveBackendReceipt{}, errors.New("backend receipt names identities without private evidence")
	}
	terminal, unknown := 0, 0
	for _, receipt := range monitor.Backends {
		if receipt.Backend.Attempt != r.Attempt {
			return recallObserveBackendReceipt{}, errors.New("backend receipt belongs to another attempt")
		}
		switch receipt.State {
		case "terminal":
			if !receipt.Backend.complete(r) {
				return recallObserveBackendReceipt{}, errors.New("pending identity cannot be terminal")
			}
			terminal++
		case "unknown":
			unknown++
		default:
			return recallObserveBackendReceipt{}, errors.New("invalid backend terminal state")
		}
	}
	if terminal != monitor.Summary.Terminal || unknown > monitor.Summary.Unknown {
		return recallObserveBackendReceipt{}, errors.New("retained backend summary differs from private identities")
	}
	if !evidencePresent && monitor.Summary.Unknown == 0 {
		exitBytes, exitErr := os.ReadFile(filepath.Join(dir, "outcome/exit"))
		text := strings.TrimSpace(string(exitBytes))
		if exitErr != nil || text != "3" && text != "2" {
			return recallObserveBackendReceipt{}, errors.New("empty backend confirmation without preread refusal cannot clear host hold")
		}
	}
	return monitor.Summary, nil
}
