package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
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
	Application  string                        `json:"application,omitempty"`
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

type recallBackendTarget struct {
	Instance          string `json:"instance"`
	Address           string `json:"address"`
	ProductionAddress string `json:"production_address"`
	InstancePrefix    string `json:"instance_prefix"`
	NeighbourPrefix   string `json:"neighbour_prefix"`
}

func (r recallObserveRequest) backendTarget() recallBackendTarget {
	return recallBackendTarget{Instance: r.Instance.Name, Address: r.Instance.Address, ProductionAddress: r.ProductionAddress, InstancePrefix: r.InstancePrefix, NeighbourPrefix: r.NeighbourPrefix}
}

type recallObserveActivity interface {
	activity(context.Context, recallBackendTarget, recallObserveBackend) (*recallObserveBackend, error)
	signal(context.Context, recallBackendTarget, recallObserveBackend, bool) (bool, error)
}

type writerRecallObserveActivity struct{}

func observeSQLString(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// A clone keeps the mark of the copy it was cloned from, so the mark names a scratch instance and
// not always this one: the address is what tells the target.
func recallObserveGuardSQL(t recallBackendTarget) string {
	return `begin; set local statement_timeout='5000ms'; do $guard$ begin
if (select inet_server_addr() = ` + observeSQLString(t.Address) + `::inet and inet_server_addr() <> ` + observeSQLString(t.ProductionAddress) + `::inet and current_database()='dispatch'
and (select count(*)=1 and bool_and(left(instance,length(` + observeSQLString(t.InstancePrefix) + `))=` + observeSQLString(t.InstancePrefix) + `) from copy_scratch.marker)
and left(` + observeSQLString(t.Instance) + `,length(` + observeSQLString(t.InstancePrefix) + `))=` + observeSQLString(t.InstancePrefix) + `
and not exists(select 1 from pg_database where datname not in ('dispatch','dispatch_rank','postgres','template0','template1','cloudsqladmin') and left(datname,length(` + observeSQLString(t.NeighbourPrefix) + `))<>` + observeSQLString(t.NeighbourPrefix) + `)) is not true then raise exception 'scratch observation target refused'; end if; end $guard$;
`
}

func (b recallObserveBackend) identified() bool {
	return b.PID > 0 && !b.BackendStart.IsZero() && b.Database == "dispatch" && b.User != "" &&
		(strings.HasPrefix(b.Application, "a56-observe:") || strings.HasPrefix(b.Application, "a56-run:"))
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

func (writerRecallObserveActivity) activity(ctx context.Context, t recallBackendTarget, b recallObserveBackend) (*recallObserveBackend, error) {
	if !b.identified() {
		return nil, errors.New("pending backend identity cannot be read as terminal")
	}
	sql := recallObserveGuardSQL(t) + fmt.Sprintf("select json_build_object('pid',pid,'backend_start',backend_start,'database',datname,'user',usename,'application',application_name) from pg_stat_activity where pid=%d; commit;", b.PID)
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

func (writerRecallObserveActivity) signal(ctx context.Context, t recallBackendTarget, b recallObserveBackend, terminate bool) (bool, error) {
	if !b.identified() {
		return false, errors.New("pending backend receives no signal")
	}
	function := "pg_cancel_backend"
	if terminate {
		function = "pg_terminate_backend"
	}
	data, err := writerRecallObserveSQL(ctx, recallObserveGuardSQL(t)+"select "+function+"(pid) from pg_stat_activity where "+recallObserveBackendPredicate(b)+"; commit;")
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

func confirmRecallBackend(ctx context.Context, t recallBackendTarget, backend recallObserveBackend, activity recallObserveActivity) recallObservePrivateBackend {
	receipt := recallObservePrivateBackend{Backend: backend, State: "unknown"}
	for step := range 3 {
		live, readErr := activity.activity(ctx, t, backend)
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
		live, readErr = activity.activity(ctx, t, backend)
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
		sent, signalErr := activity.signal(ctx, t, backend, step == 1)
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
	return receipt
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
				receipt = confirmRecallBackend(ctx, r.backendTarget(), backend, activity)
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

const recallRunMonitorSchema = "recall-run-monitor-v1"

type recallSessionsRequest struct {
	Schema      string              `json:"schema"`
	Attempt     string              `json:"attempt"`
	Application string              `json:"application"`
	Target      recallBackendTarget `json:"target"`
	Seconds     int                 `json:"seconds"`
}

type recallSessionActivity interface {
	recallObserveActivity
	tagged(context.Context, recallBackendTarget, string) ([]recallObserveBackend, error)
}

func recallRunApplication(attempt string) string {
	sum := sha256.Sum256([]byte(attempt))
	return "a56-run:" + hex.EncodeToString(sum[:8])
}

func (r recallSessionsRequest) validate() error {
	if r.Schema != "recall-sessions-request-v1" || !recallKubeName.MatchString(r.Attempt) || r.Application != recallRunApplication(r.Attempt) {
		return errors.New("the session request does not name its attempt's own application_name tag")
	}
	for _, raw := range []string{r.Target.Address, r.Target.ProductionAddress} {
		if address, err := netip.ParseAddr(raw); err != nil || address.Zone() != "" {
			return errors.New("the session request's addresses must be unzoned IP addresses")
		}
	}
	if r.Target.Address == r.Target.ProductionAddress || r.Target.InstancePrefix == "" || r.Target.NeighbourPrefix == "" || !strings.HasPrefix(r.Target.Instance, r.Target.InstancePrefix) {
		return errors.New("the session request does not name a guarded scratch instance")
	}
	if r.Seconds <= 0 || r.Seconds > 3600 {
		return errors.New("the session confirmation needs a bound of 1 s to 1 h")
	}
	return nil
}

func (writerRecallObserveActivity) tagged(ctx context.Context, t recallBackendTarget, application string) ([]recallObserveBackend, error) {
	data, err := writerRecallObserveSQL(ctx, recallObserveGuardSQL(t)+"select coalesce(json_agg(json_build_object('pid',pid,'backend_start',backend_start,'database',datname,'user',usename,'application',application_name)),'[]') from pg_stat_activity where datname='dispatch' and usename=current_user and application_name="+observeSQLString(application)+"; commit;")
	if err != nil {
		return nil, err
	}
	var live []recallObserveBackend
	if json.Unmarshal(data, &live) != nil {
		return nil, errors.New("unreadable scratch activity identities")
	}
	return live, nil
}

func runRecallSessions(args []string) error {
	fs := newCommandFlagSet("recall-sessions", "-request /etc/recall/recall.sessions -private /work/recall-private",
		`Confirms, inside a prepared recall writer once its run-mode check has ended, that the check's
database sessions ended. The check sets no application_name of its own in run mode, so the
writer gave its CB_RECALL_COPY_DSN the attempt's tag, a56-run: and the first 16 hexadecimal
digits of the attempt name's SHA-256, which -request names with the guarded scratch target and
the confirmation's bound. Through the writer's scratch login (the PG* environment) it reads
pg_stat_activity on the guarded instance for the backends of database dispatch, the login's own
user and exactly that tag, and no other selector. It cancels, then terminates, each one still
running, rechecking its PID, backend_start, database, user and tag in each guarded statement,
with the observation writer's exact-backend code. It writes its private per-backend receipt to
outcome/monitor.json under -private and exits 5 while any backend is still running or unread,
which holds the attempt's host and copy. It runs only inside that writer: any other request or
claim path, or a writable /etc/recall, is refused before any read.`)
	request := fs.String("request", "", "the writer's read-only recall.sessions control: attempt, tag, scratch target and bound (required)")
	private := fs.String("private", "", "the writer's retained claim mount, where outcome/monitor.json is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("recall-sessions takes no positional arguments")
	}
	if *request != "/etc/recall/recall.sessions" || *private != "/work/recall-private" || syscall.Access("/etc/recall", 2) == nil {
		return errRecallCustody
	}
	return recallRunSessions(context.Background(), *request, *private, writerRecallObserveActivity{})
}

func recallRunSessions(ctx context.Context, requestPath, private string, activity recallSessionActivity) error {
	var r recallSessionsRequest
	if _, err := readRecallDispositionJSON(requestPath, &r); err != nil {
		return errors.New("the session request is unreadable")
	}
	if err := r.validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(private) {
		return errors.New("the session receipt needs the writer's absolute claim mount")
	}
	limit := time.Duration(r.Seconds) * time.Second
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	monitor := recallObserveMonitor{Schema: recallRunMonitorSchema, Attempt: r.Attempt, Application: r.Application, StartedAt: time.Now().UTC(), LimitSeconds: limit.Seconds(),
		Summary: recallObserveBackendReceipt{Schema: recallRunMonitorSchema, Attempt: r.Attempt, Unknown: 1}}
	if backends, err := activity.tagged(ctx, r.Target, r.Application); err == nil {
		monitor.Summary.Unknown = 0
		for _, backend := range backends {
			backend.Attempt, backend.Instance, backend.Address = r.Attempt, r.Target.Instance, r.Target.Address
			receipt := recallObservePrivateBackend{Backend: backend, State: "unknown"}
			if backend.Database == "dispatch" && backend.Application == r.Application {
				receipt = confirmRecallBackend(ctx, r.Target, backend, activity)
			}
			monitor.Backends = append(monitor.Backends, receipt)
			if receipt.State == "terminal" {
				monitor.Summary.Terminal++
			} else {
				monitor.Summary.Unknown++
			}
		}
	}
	monitor.EndedAt = time.Now().UTC()
	monitor.Summary.ConfirmedAt = monitor.EndedAt
	if err := writeRecallDispositionJSON(filepath.Join(private, "outcome", "monitor.json"), monitor); err != nil {
		return errors.New("the session receipt could not be written")
	}
	if monitor.Summary.Unknown != 0 {
		return exitStatusError{5, errors.New("the check's tagged sessions are still running or unread; its host and copy stay held")}
	}
	return nil
}
