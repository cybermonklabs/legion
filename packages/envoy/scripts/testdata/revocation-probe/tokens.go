package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// tokensRows is every row tokens mode reports.
var tokensRows = []string{
	"tokens.issuer-keys.add",
	"tokens.issuer-keys.eligibility",
	"tokens.issuer-keys.activate",
	"tokens.continuity.refresh-while-live",
	"tokens.continuity.approved-code-redeemed",
	"tokens.continuity.access-at-120s",
	"tokens.continuity.pending-code-at-120s",
	"tokens.cross.candidate-holder-baseline-broker",
	"tokens.cross.baseline-holder-candidate-broker",
	"tokens.proof.compact-accepted",
	"tokens.proof.json-refused",
	"tokens.edge.workspace-corrupt",
	"tokens.edge.workspace-valid",
	"tokens.edge.outside-forged",
	"tokens.edge.outside-valid",
	"tokens.principal.person",
	"tokens.principal.workload",
	"tokens.principal.baseline-parity",
	"tokens.validity.delay-0s",
	"tokens.validity.delay-3s",
	"tokens.validity.delay-4.9s",
	"tokens.validity.waiters",
	"tokens.validity.exhausted",
	"tokens.validity.cache-expiry",
	"tokens.bucket.drained",
	"tokens.bucket.bounded",
	"tokens.bucket.approval-control",
	"tokens.bucket.signin-control",
	"tokens.batch.mixed",
	"tokens.batch.duplicates",
	"tokens.batch.oversize",
	"tokens.batch.whole-query-failure",
}

// The lifetimes tokens mode's candidate broker runs under: refresh60/access900/device900. The
// refresh token is a machine login's launcher credential (BROKER_LAUNCHER_CREDENTIAL_SECONDS); the
// device code lives the broker's own 15 minutes (machineLoginPendingTTL).
const (
	tokensRefreshSeconds = 60
	tokensAccessSeconds  = 900
	tokensDeviceSeconds  = 900
	// keyEligibleAfter is how long after issuer-keys add a staged key may be activated.
	keyEligibleAfter = 2 * time.Minute
	// continuityAfter is how long after activation the old key's access token and pending user
	// code are used: past the refresh-only cutoff, activation plus the refresh lifetime.
	continuityAfter = 120 * time.Second
	// revocationBound is the bound: a holder admits a revoked credential at most
	// this long after the revocation was sent, which is before its commit.
	revocationBound = 10 * time.Second
	// windowSlack is the work a verifier does after its deadline check and before the decision
	// reaches its caller, which outsideItsWindow allows a decision past its answer's deadline.
	windowSlack = 250 * time.Millisecond
	// drainAddress is the source address the introspection bucket is drained from and the
	// controls are sent from, through BROKER_TRUSTED_PROXY_HEADER.
	drainAddress = "10.77.0.1"
)

// tokensWorld is tokens mode's brokers and credentials.
type tokensWorld struct {
	o          options
	rep        *report
	iss        *issuer
	candidate  *broker
	baseline   *broker
	clockFile  string
	apiToken   string
	key        *ecdsa.PrivateKey
	adaUID     string
	leeUID     string
	jobUID     string
	adaSession string
	leeSession string
	// snapshot reads the candidate database's tables for the edge rows; nil reads them through
	// REVOCATION_PROBE_DATABASE_URL (snapshotTables). A test sets a stand-in's.
	snapshot func(context.Context) (map[string]tableState, error)
}

func runTokens(ctx context.Context, rep *report, o options) error {
	iss, signInSecret, err := standUp(o.dir)
	if err != nil {
		return err
	}
	dispatch, err := newDispatchStand()
	if err != nil {
		return err
	}
	// The stand answers lee not held with no deadline, as Dispatch's person route leaves
	// not_held_until unset, and every other person not held with a deadline.
	dispatch.setNoDeadline(lee)
	dispatchTokenFile, err := writeSecret(o.dir, "dispatch-access-token", dispatch.token)
	if err != nil {
		return err
	}
	secrets := []storedSecret{
		{Name: secretsPrefix + "ada-agent-token", Tags: map[string]string{"owner": ada, "tier": "agent"}, Value: "ada-agent-token-stand-in"},
		{Name: secretsPrefix + "ada-human-key", Tags: map[string]string{"owner": ada, "tier": "human"}, Value: "ada-human-key-stand-in"},
		{Name: secretsPrefix + "service-token", Tags: map[string]string{"owner": serviceName, "tier": "agent"}, Value: "service-token-stand-in"},
	}
	secretsFile, err := writeJSONFile(o.dir, "memory-secrets.json", map[string]any{"secrets": secrets})
	if err != nil {
		return err
	}
	shared := append(commonSettings(iss, signInSecret, secretsFile),
		"BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For",
		"BROKER_MACHINE_LOGIN_URL=http://127.0.0.1/credentials/machine",
		"BROKER_ACCESS_TOKEN_SECONDS="+strconv.Itoa(tokensAccessSeconds),
		"BROKER_LAUNCHER_CREDENTIAL_SECONDS="+strconv.Itoa(tokensRefreshSeconds),
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS="+adaPodAccount+"="+project+"="+ada+" "+leePodAccount+"="+project+"="+lee,
		"BROKER_EXCHANGE_JOB_ACCOUNTS="+jobAccount+"="+project+"="+jobSession,
		"BROKER_SERVICE_LOGINS="+registrarService+"="+registrarAccount+" "+serviceName+"="+serviceLoginAccount+" "+personService+"="+adaOperatorAccount,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+adaPodAccount+" "+registrarAccount+"="+leePodAccount,
		"BROKER_SERVICES="+serviceName+"="+servicePodAccount,
		"BROKER_POD_OPERATORS="+ada+"="+adaOperatorAccount,
	)
	// The candidate asks the Dispatch stand-in about holds.
	candidateSettings := append(append([]string{}, shared...),
		"BROKER_HOLD_REQUIRES_DEADLINE=true",
		"BROKER_PROJECT_ACCESS_URL="+dispatch.url,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+dispatchTokenFile,
	)
	stack, err := handshake(ctx, o, map[string][]string{"candidate": candidateSettings, "baseline": shared})
	if err != nil {
		return err
	}
	key, err := proof.NewKey()
	if err != nil {
		return err
	}
	w := &tokensWorld{
		o: o, rep: rep, iss: iss,
		candidate: newBroker(stack.Brokers["candidate"]), baseline: newBroker(stack.Brokers["baseline"]),
		clockFile: stack.ClockFile, apiToken: iss.mint(apiAccount, brokerAudience, ""), key: key,
		adaUID: newPodUID("ada-worker"), leeUID: newPodUID("lee-worker"), jobUID: newPodUID("job"),
		adaSession: "revocation-ada-session", leeSession: "revocation-lee-session",
	}
	// The broker's clock one second ahead of every holder's, for the whole run.
	if err := setClockOffset(w.clockFile, "1s"); err != nil {
		return err
	}
	registrar := iss.mint(registrarAccount, brokerAudience, "")
	for _, b := range []*broker{w.candidate, w.baseline} {
		if err := b.register(ctx, iss.mint(adaPodAccount, brokerAudience, w.adaUID), w.adaSession, registrar); err != nil {
			return err
		}
	}
	if err := w.candidate.register(ctx, iss.mint(leePodAccount, brokerAudience, w.leeUID), w.leeSession, registrar); err != nil {
		return err
	}
	leeToken, err := w.candidate.exchange(ctx, key, exchangeForm(iss.mint(leePodAccount, exchangeAudience, w.leeUID), w.leeSession), "")
	if err != nil {
		return fmt.Errorf("lee's exchange: %w", err)
	}

	staged, stagedAt := w.stageKey(ctx)
	// The edge rows run seconds after the stack came up, before any row enrolls a pod or opens a
	// request, so the broker's sweeper finds nothing lapsed, overdue or past its expiry to change
	// between a snapshot of their tables and the next.
	w.edgeRows(ctx)
	w.crossRows(ctx)
	w.proofRows(ctx)
	w.principalRows(ctx)
	for _, delay := range []time.Duration{0, 3 * time.Second, 4900 * time.Millisecond} {
		w.validityRow(ctx, delay)
	}
	w.waitersRow(ctx)
	w.exhaustedRow(ctx)
	w.cacheExpiryRow(ctx)
	w.bucketRows(ctx)
	w.batchRows(ctx, leeToken)
	w.wholeQueryRow(ctx)
	if staged != "" {
		w.rotation(ctx, staged, stagedAt)
	}
	return nil
}

// setClockOffset writes the broker's introspection clock offset file
// (BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE), a new file renamed over the old as
// OffsetFileClock asks.
func setClockOffset(path, offset string) error {
	if path == "" {
		return fmt.Errorf("brokers.json names no introspection clock offset file")
	}
	temporary := path + ".next"
	if err := os.WriteFile(temporary, []byte(offset+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// adaToken is a fresh access token of ada's pod, exchanged at the candidate broker.
func (w *tokensWorld) adaToken(ctx context.Context) (string, error) {
	return w.candidate.exchange(ctx, w.key, exchangeForm(w.iss.mint(adaPodAccount, exchangeAudience, w.adaUID), w.adaSession), "")
}

// --- Issuer keys --------------------------------------------------------------------------

// issuerKey is one key as issuer-keys list prints it.
type issuerKey struct {
	state, created, eligible, activated, verifyUntil string
}

var stagedLine = regexp.MustCompile(`staged key (\S+), which can be activated`)

// issuerKeys runs cipherd issuer-keys with args on the candidate's database.
func (w *tokensWorld) issuerKeys(ctx context.Context, args ...string) (int, string, error) {
	return runCommand(ctx, []string{"BROKER_DATABASE_URL=" + w.o.databaseURL}, w.o.cipherBinary, append([]string{"issuer-keys"}, args...)...)
}

// listKeys is issuer-keys list, by key id.
func (w *tokensWorld) listKeys(ctx context.Context) (map[string]issuerKey, error) {
	code, out, err := w.issuerKeys(ctx, "list")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("issuer-keys list exited %d: %v %s", code, err, strings.TrimSpace(out))
	}
	keys := map[string]issuerKey{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		values := map[string]string{}
		for _, field := range fields[1:] {
			if name, value, ok := strings.Cut(field, "="); ok {
				values[name] = value
			}
		}
		keys[fields[0]] = issuerKey{state: values["state"], created: values["created"], eligible: values["eligible"],
			activated: values["activated"], verifyUntil: values["verify_until"]}
	}
	return keys, nil
}

// stageKey runs issuer-keys add and list and an early activate, reporting add and eligibility,
// and answers the staged key's id and when it was staged ("" when it could not be).
func (w *tokensWorld) stageKey(ctx context.Context) (string, time.Time) {
	stagedAt := time.Now()
	code, out, err := w.issuerKeys(ctx, "add")
	match := stagedLine.FindStringSubmatch(out)
	if err != nil || code != 0 || match == nil {
		w.rep.add("tokens.issuer-keys.add", false, "cipherd issuer-keys add exits 0 and names the staged key",
			fmt.Sprintf("it exited %d (%v): %s", code, err, firstLine(out)), nil)
		return "", stagedAt
	}
	id := match[1]
	keys, err := w.listKeys(ctx)
	if err != nil {
		w.rep.add("tokens.issuer-keys.add", false, "issuer-keys list reads the staged key back", err.Error(), nil)
		return "", stagedAt
	}
	active := ""
	for other, key := range keys {
		if key.state == "active" {
			active = other
		}
	}
	w.rep.check("tokens.issuer-keys.add", keys[id].state == "staged" && active != "",
		"issuer-keys add stages a key, and list reads it as staged beside the active key",
		fmt.Sprintf("add staged %s; list reads it %q and the active key %q", id, keys[id].state, active),
		map[string]any{"staged": id, "active": active})
	created, errCreated := time.Parse(time.RFC3339, keys[id].created)
	eligible, errEligible := time.Parse(time.RFC3339, keys[id].eligible)
	early, earlyOut, _ := w.issuerKeys(ctx, "activate", id)
	gap := eligible.Sub(created)
	w.rep.check("tokens.issuer-keys.eligibility",
		errCreated == nil && errEligible == nil && gap >= keyEligibleAfter-time.Second && gap <= keyEligibleAfter+time.Second && early == 1,
		"the staged key is eligible 2 minutes after it was created, and activate refuses it before then",
		fmt.Sprintf("list reads created %s and eligible %s (%.0fs apart); an activate at once exited %d: %s",
			keys[id].created, keys[id].eligible, gap.Seconds(), early, firstLine(earlyOut)),
		map[string]any{"eligible_after_seconds": gap.Seconds(), "early_activate_exit": early})
	return id, stagedAt
}

// rotation waits for the staged key's eligibility, issues the old key's credentials immediately
// before activation, activates it, and holds each credential to its continuity row.
func (w *tokensWorld) rotation(ctx context.Context, id string, stagedAt time.Time) {
	pause(ctx, time.Until(stagedAt.Add(keyEligibleAfter+2*time.Second)))
	b := w.candidate
	oldAccess, errAccess := w.adaToken(ctx)
	_, oldAnswer, _, _ := b.introspect(ctx, oldAccess, w.apiToken)
	refreshLogin, errRefresh := b.authorize(ctx, ada, "revocation-refresh-host")
	var oldRefresh string
	if errRefresh == nil {
		if errRefresh = b.approveLogin(ctx, refreshLogin, ada, w.apiToken); errRefresh == nil {
			_, oldRefresh, errRefresh = b.redeem(ctx, refreshLogin)
		}
	}
	approvedCode, errApproved := b.authorize(ctx, ada, "revocation-approved-host")
	if errApproved == nil {
		errApproved = b.approveLogin(ctx, approvedCode, ada, w.apiToken)
	}
	pendingCode, errPending := b.authorize(ctx, ada, "revocation-pending-host")

	// The staged key's eligibility is read on the database's clock; an activate a moment early
	// is refused and tried again, a second apart, a few times.
	code, out, err := w.issuerKeys(ctx, "activate", id)
	for attempt := 0; attempt < 10 && err == nil && code != 0; attempt++ {
		pause(ctx, time.Second)
		code, out, err = w.issuerKeys(ctx, "activate", id)
	}
	activated := time.Now()
	keys, errList := w.listKeys(ctx)
	retained := ""
	var retainedUntil time.Time
	for other, key := range keys {
		if key.state == "verifying" {
			retained = other
			retainedUntil, _ = time.Parse(time.RFC3339, key.verifyUntil)
		}
	}
	// A replaced key whose signed credentials include one with no expiry verifies "unbounded",
	// which covers the old access token too.
	coversAccess := oldAnswer.ExpiresAt > 0 && (keys[retained].verifyUntil == "unbounded" ||
		!retainedUntil.Before(time.Unix(oldAnswer.ExpiresAt, 0).Add(-time.Second)))
	w.rep.check("tokens.issuer-keys.activate",
		err == nil && code == 0 && errList == nil && keys[id].state == "active" && retained != "" && coversAccess,
		"activate makes the staged key the signer, and the key it replaces verifies until the latest end of the credentials it signed (the old access token's exp among them)",
		fmt.Sprintf("activate exited %d: %s; list reads %s %q and the replaced key %s verifying until %s, against the old access token's exp %s",
			code, firstLine(out), id, keys[id].state, retained, keys[retained].verifyUntil, time.Unix(oldAnswer.ExpiresAt, 0).UTC().Format(time.RFC3339)),
		map[string]any{"activated": activated.UTC().Format(time.RFC3339), "verify_until": keys[retained].verifyUntil,
			"refresh_seconds": tokensRefreshSeconds, "access_seconds": tokensAccessSeconds, "device_seconds": tokensDeviceSeconds})

	// Right after activation an old-key issuance either committed before it or is refused 500
	// server_error uncommitted by the store's generation fence, which reloads the ring on that
	// refusal (oauth.issuerRefusal); a client sends a new request with a new proof.
	renewed, renewal := "", issuance{err: errRefresh, started: time.Now()}
	if errRefresh == nil {
		renewal = sendIssuance(ctx, func() error {
			var err error
			renewed, err = b.refresh(ctx, refreshLogin.key, oldRefresh)
			return err
		})
	}
	renewedActive := false
	if renewal.err == nil {
		_, answer, _, _ := b.introspect(ctx, renewed, w.apiToken)
		renewedActive = answer.Active
	}
	w.rep.check("tokens.continuity.refresh-while-live", renewal.err == nil && renewedActive,
		"the old key's refresh token, used while it lives, renews into a live access token, after at most the fence's retryable 500 server_error answered with new requests and new proofs",
		fmt.Sprintf("refreshed from %.1fs after activation: %s; the renewed token introspects active %t", renewal.started.Sub(activated).Seconds(), renewal, renewedActive),
		renewal.detail())

	redeemed, redemption := "", issuance{err: errApproved, started: time.Now()}
	if errApproved == nil {
		redemption = sendIssuance(ctx, func() error {
			var err error
			redeemed, _, err = b.redeem(ctx, approvedCode)
			return err
		})
	}
	redeemedActive := false
	if redemption.err == nil {
		_, answer, _, _ := b.introspect(ctx, redeemed, w.apiToken)
		redeemedActive = answer.Active
	}
	w.rep.check("tokens.continuity.approved-code-redeemed", redemption.err == nil && redeemedActive,
		"a device code approved before activation redeems after it into a live access token, after at most the fence's retryable 500 server_error answered with new requests and new proofs",
		fmt.Sprintf("the code approved before activation, redeemed from %.1fs after it: %s; its access token introspects active %t", redemption.started.Sub(activated).Seconds(), redemption, redeemedActive),
		redemption.detail())

	pause(ctx, time.Until(activated.Add(continuityAfter)))
	at := time.Since(activated)
	accessActive, accessAdmitted := false, errAccess
	if errAccess == nil {
		_, answer, _, _ := b.introspect(ctx, oldAccess, w.apiToken)
		accessActive = answer.Active
		transport := newHolderTransport()
		if v, err := newVerifier(b.base, w.apiToken, transport, 10*time.Second); err == nil {
			_, accessAdmitted = verify(ctx, v, w.key, oldAccess)
		} else {
			accessAdmitted = err
		}
	}
	w.rep.check("tokens.continuity.access-at-120s", errAccess == nil && accessActive && accessAdmitted == nil,
		"the old key's pod access token, issued before activation, is live and admitted 120 s after it, past the refresh-only cutoff",
		fmt.Sprintf("%.1fs after activation the old access token introspects active %t and the verifier admits it: %s", at.Seconds(), accessActive, errText(accessAdmitted)), nil)

	if errPending == nil {
		if errPending = b.approveLogin(ctx, pendingCode, ada, w.apiToken); errPending == nil {
			_, _, errPending = b.redeem(ctx, pendingCode)
		}
	}
	w.rep.check("tokens.continuity.pending-code-at-120s", errPending == nil,
		"the old key's pending user code, approved 120 s after activation through the real routes, redeems",
		fmt.Sprintf("%.1fs after activation the pending code was approved and redeemed: %s", time.Since(activated).Seconds(), errText(errPending)), nil)
}

// issuanceTries bounds the requests sendIssuance sends, one a second, inside the ring's 60 s
// reload.
const issuanceTries = 10

// issuance is a token request sent again, each time with a new DPoP proof, while the token
// endpoint answered it 500 server_error: when it started, how many requests it took, the first
// one's error and the last one's.
type issuance struct {
	started time.Time
	tries   int
	first   error
	err     error
}

// sendIssuance sends send until it succeeds, answers anything but 500 server_error, or has been
// sent issuanceTries times, a second apart. Each send builds a new request with a new proof.
func sendIssuance(ctx context.Context, send func() error) issuance {
	got := issuance{started: time.Now()}
	for {
		got.tries++
		got.err = send()
		if got.tries == 1 {
			got.first = got.err
		}
		var refused *tokenRefusal
		retryable := errors.As(got.err, &refused) && refused.status == http.StatusInternalServerError && refused.code == "server_error"
		if !retryable || got.tries >= issuanceTries || !pause(ctx, time.Second) {
			return got
		}
	}
}

func (i issuance) String() string {
	if i.tries == 0 {
		return "not sent: " + errText(i.err)
	}
	return fmt.Sprintf("the first request answered %s; %d request(s) in all, the last answered %s", errText(i.first), i.tries, errText(i.err))
}

// detail is the issuance's numbers and answers for its row.
func (i issuance) detail() map[string]any {
	if i.tries == 0 {
		return map[string]any{"requests": 0, "not_sent": errText(i.err)}
	}
	return map[string]any{"requests": i.tries, "first_answer": errText(i.first), "last_answer": errText(i.err)}
}

// --- Holders of two builds against brokers of two builds --------------------------------------------

// holderInput and holderOutput are cmd/cipherd/testdata/released-scalar-client's standard input
// and output: the probe that runs one build's Verifier.
type holderInput struct {
	BrokerURL    string   `json:"broker_url"`
	AccountToken string   `json:"account_token"`
	KeyPKCS8     []byte   `json:"key_pkcs8"`
	Tokens       []string `json:"tokens"`
}

type holderOutput struct {
	Commit  string `json:"commit"`
	Version string `json:"version"`
	Results []struct {
		Outcome string `json:"outcome"`
	} `json:"results"`
}

// runHolder runs the holder binary on tokens at brokerURL, the credentials on its standard input.
func (w *tokensWorld) runHolder(ctx context.Context, binary, brokerURL string, tokens []string) (holderOutput, error) {
	pkcs8, err := x509.MarshalPKCS8PrivateKey(w.key)
	if err != nil {
		return holderOutput{}, err
	}
	input, err := json.Marshal(holderInput{BrokerURL: brokerURL, AccountToken: w.apiToken, KeyPKCS8: pkcs8, Tokens: tokens})
	if err != nil {
		return holderOutput{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	command := exec.CommandContext(runCtx, binary)
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + w.o.dir}
	command.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return holderOutput{}, fmt.Errorf("%s: %v: %s", filepath.Base(binary), err, firstLine(stderr.String()))
	}
	var out holderOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return holderOutput{}, fmt.Errorf("%s printed no output it reads: %w", filepath.Base(binary), err)
	}
	return out, nil
}

// directAnswer is one introspection answer as the cross row reads it from the broker itself: its
// status, whether it is active, and whether its body names valid_for at all.
type directAnswer struct {
	status   int
	active   bool
	validFor bool
}

// activeWithoutValidity is the baseline broker's answer the cross row is about: 200, active, and
// no valid_for. broker_unreachable is also the strict holder's outcome for a baseline that refused
// its call (a 401, a 429, a 5xx or no answer), so the row passes only on this answer.
func (a directAnswer) activeWithoutValidity() bool {
	return a.status == http.StatusOK && a.active && !a.validFor
}

// baselineRefused is the cross row's verdict on the candidate's strict holder: the baseline
// answered its token active with no valid_for, and the holder refused that answer as the broker
// unavailable.
func baselineRefused(direct directAnswer, outcome string) bool {
	return direct.activeWithoutValidity() && outcome == "broker_unreachable"
}

// readDirect introspects token at b as the listed caller whose token bearer is, and reads the
// answer as directAnswer.
func readDirect(ctx context.Context, b *broker, token, bearer string) (directAnswer, error) {
	status, read, got, err := b.introspect(ctx, token, bearer)
	if err != nil {
		return directAnswer{status: status}, err
	}
	_, named := got.fields()["valid_for"]
	return directAnswer{status: status, active: read.Active, validFor: named || read.ValidFor != nil}, nil
}

func (w *tokensWorld) crossRows(ctx context.Context) {
	baselineToken, err := w.baseline.exchange(ctx, w.key, exchangeForm(w.iss.mint(adaPodAccount, exchangeAudience, w.adaUID), w.adaSession), "")
	var direct directAnswer
	var out holderOutput
	if err == nil {
		direct, err = readDirect(ctx, w.baseline, baselineToken, w.apiToken)
	}
	if err == nil {
		out, err = w.runHolder(ctx, w.o.candidateHold, w.baseline.base, []string{baselineToken})
	}
	outcome := ""
	if err == nil && len(out.Results) == 1 {
		outcome = out.Results[0].Outcome
	}
	w.rep.check("tokens.cross.candidate-holder-baseline-broker", err == nil && baselineRefused(direct, outcome) && out.Commit == w.o.head,
		"the baseline broker, introspected directly, answers its own token 200, active, with no valid_for; the candidate's strict holder, against that broker, reports the broker unavailable for that token and admits nothing",
		fmt.Sprintf("the baseline broker answered its token's introspection %d, active %t, valid_for named %t; the holder of %s answered %q for it: %s",
			direct.status, direct.active, direct.validFor, shortCommit(out.Commit), outcome, errText(err)),
		map[string]any{"holder_commit": out.Commit, "holder_version": out.Version, "outcome": outcome,
			"baseline_answer": map[string]any{"status": direct.status, "active": direct.active, "valid_for_named": direct.validFor}})

	candidateToken, err := w.adaToken(ctx)
	out = holderOutput{}
	if err == nil {
		out, err = w.runHolder(ctx, w.o.baselineHold, w.candidate.base, []string{candidateToken})
	}
	outcome = ""
	if err == nil && len(out.Results) == 1 {
		outcome = out.Results[0].Outcome
	}
	w.rep.check("tokens.cross.baseline-holder-candidate-broker", err == nil && outcome == "verified" && out.Commit == w.o.baseline,
		"the baseline's holder, against the candidate broker, reads its additive answer and admits the token",
		fmt.Sprintf("the holder of %s answered %q for the candidate broker's token: %s", shortCommit(out.Commit), outcome, errText(err)),
		map[string]any{"holder_commit": out.Commit, "holder_version": out.Version, "outcome": outcome})
}

// --- Compact proofs only, at a route Cipher's shared JWS routine reads first ------------------------

// jsonSerializations is a compact JWS's two JSON forms, each carrying exactly its three segments,
// as internal/cipher/jws/jwstest builds them.
func jsonSerializations(compact string) map[string]string {
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		return nil
	}
	flattened, _ := json.Marshal(map[string]string{"protected": parts[0], "payload": parts[1], "signature": parts[2]})
	general, _ := json.Marshal(map[string]any{"payload": parts[1], "signatures": []map[string]string{{"protected": parts[0], "signature": parts[2]}}})
	return map[string]string{"flattened JSON": string(flattened), "general JSON": string(general)}
}

// proofJTI is the jti a compact proof's payload carries, "" for none.
func proofJTI(compact string) string {
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	_ = json.Unmarshal(payload, &claims)
	return claims.JTI
}

// corruptSignature is compact with the first bit of its signature flipped, as the module's
// jwstest.BadSignature makes the shared JWS table's "bad signature" row (a package of test helpers,
// which this command does not link): the protected header and the payload are as signed, so the
// compact parse still reads every claim, the jti and login_hint among them, and the signature
// verifies under no key.
func corruptSignature(compact string) (string, error) {
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		return "", errors.New("not a compact JWS of three segments")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) == 0 {
		return "", errors.New("its signature segment is not one or more bytes of unpadded base64url")
	}
	signature[0] ^= 0x80
	return parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// selfPath is the session route proofRows sends its proofs to. Its session authentication
// (sessionAuth, through server.sessionCaller) hands the Proof header to proof.Verifier.Verify,
// whose first step, before it reads any claim, enrollment or jti, is Cipher's shared JWS routine,
// jws.Verify. No other reader of the header runs before it.
const selfPath = "/v1/enrollments/self"

// sharedJWSRefusal is the error words of selfPath's 401 PROOF_INVALID for a proof jws.Verify does
// not parse as one compact ES256 JWS: proof.ErrInvalid wrapping jws.Verify's own refusal.
const sharedJWSRefusal = "proof invalid: not a single compact ES256 JWS"

// sendSelf signs a fresh session proof of p's enrollment for GET selfPath at the candidate, sends
// it in serialization ("compact", or one of jsonSerializations' names), and answers the broker's
// answer and the proof's jti.
func (w *tokensWorld) sendSelf(ctx context.Context, p pod, serialization string) (answer, string, error) {
	compact, err := proof.Sign(p.key, p.enrollmentID, http.MethodGet, w.candidate.base+selfPath, time.Now())
	if err != nil {
		return answer{}, "", err
	}
	text := compact
	if serialization != "compact" {
		text = jsonSerializations(compact)[serialization]
	}
	got, err := w.candidate.send(ctx, http.MethodGet, selfPath, "", nil, "", http.Header{"Proof": {text}})
	return got, proofJTI(compact), err
}

// proofRows sends three fresh, otherwise valid session proofs of an enrollment it makes itself to
// selfPath: one in each JSON serialization, flattened and general, then the compact control. Each
// proof is signed apart, so each carries a jti of its own and no JSON form is refused for a jti
// another proof spent: a broker whose shared routine takes JSON answers each JSON form 200, as it
// does the compact one. The token endpoint's refusal of a JSON DPoP proof is the OAuth library's,
// made before Cipher's own reread, so it counts for nothing here and no row sends one.
func (w *tokensWorld) proofRows(ctx context.Context) {
	serializations := []string{"flattened JSON", "general JSON", "compact"}
	answers, jtis, jtiDigests := map[string]string{}, map[string]bool{}, map[string]string{}
	for _, serialization := range serializations {
		answers[serialization] = "not sent"
	}
	uid := newPodUID("proof-worker")
	p, err := w.candidate.logInAndEnroll(ctx, "proof-pod", serviceName, w.iss.mint(serviceLoginAccount, brokerAudience, ""),
		uid, w.iss.mint(servicePodAccount, brokerAudience, uid))
	refused, accepted := err == nil, false
	for _, serialization := range serializations {
		if err != nil {
			break
		}
		var got answer
		var jti string
		if got, jti, err = w.sendSelf(ctx, p, serialization); err != nil {
			break
		}
		if jti != "" {
			jtis[jti] = true
		}
		jtiDigests[serialization] = digest(jti)
		answers[serialization] = strings.TrimSpace(fmt.Sprintf("%d %s", got.status, got.code()))
		if words := got.text("error"); words != "" {
			answers[serialization] += ": " + words
		}
		if serialization == "compact" {
			accepted = got.status == http.StatusOK && got.text("enrollment_id") == p.enrollmentID && got.text("kind") == "pod"
		} else if got.status != http.StatusUnauthorized || got.code() != "PROOF_INVALID" || got.text("error") != sharedJWSRefusal {
			refused = false
		}
	}
	w.rep.check("tokens.proof.json-refused", err == nil && refused && accepted && len(jtis) == len(serializations),
		"GET "+selfPath+", whose first reader of the Proof header is Cipher's shared JWS routine (proof.Verifier.Verify calls jws.Verify before it reads any claim, enrollment or jti), refuses a fresh, otherwise valid session proof of the probe's own enrollment in each JSON serialization, flattened and general, 401 PROOF_INVALID with the shared routine's words \""+sharedJWSRefusal+"\", while the compact control of the same enrollment on the same route answers 200; each of the three proofs carries a jti of its own",
		fmt.Sprintf("flattened JSON answered %s; general JSON answered %s; the compact control answered %s; %d distinct jtis of %d; %s",
			answers["flattened JSON"], answers["general JSON"], answers["compact"], len(jtis), len(serializations), errText(err)),
		map[string]any{"route": "GET " + selfPath, "answers": answers, "jti_digests": jtiDigests})
	w.rep.check("tokens.proof.compact-accepted", err == nil && accepted,
		"the compact control: a fresh compact session proof of the same enrollment, sent to GET "+selfPath+" after the two JSON forms, answers 200 naming that enrollment, a pod",
		fmt.Sprintf("it answered %s, naming its own pod enrollment: %t; %s", answers["compact"], accepted, errText(err)), nil)
}

// --- The edge's login-hint gate, through the compiled broker's edge listener ------------------------

// edgeBurst is the per-address burst of the edge's device route, 10 requests. It is written here,
// not read from the code under test (api.DefaultLauncherLimits), so each Workspace row sends one
// request more than the burst whatever the broker's limit says, and a broker whose Workspace
// refusal spends that bucket fails tokens.edge.workspace-valid.
const edgeBurst = 10

// The edge rows' callers, each the client address the edge's load balancer names second-to-last
// in X-Forwarded-For (edgeForwardedFor), which every bucket of the edge keys on: the two Workspace
// rows and the burst after them share one, and the two outside rows have their own. edgeHost is
// the machine every edge login names.
const (
	edgeWorkspaceClient = "203.0.113.21"
	edgeOutsideClient   = "203.0.113.22"
	edgeHost            = "revocation-edge-host"
)

// userCodeShape is the shape of every user code the broker's provider mints.
var userCodeShape = regexp.MustCompile(`^[0-9A-Z]{4}-[0-9A-Z]{4}$`)

// edgeRefused is whether got is the edge's 400 invalid_request naming the broker's code.
func edgeRefused(got answer, code string) bool {
	return got.status == http.StatusBadRequest && got.text("error") == "invalid_request" && got.text("code") == code
}

// edgeWorkspaceRefused is whether got is the edge gate's refusal of a person of the Workspace.
func edgeWorkspaceRefused(got answer) bool {
	return edgeRefused(got, "EDGE_WORKSPACE_LOGIN")
}

// edgeForgedRefused is whether got is the device handler's refusal of a request object whose
// signature does not verify: 400 invalid_request REQUEST_INVALID, its description the full
// verifier's words (jws.Verify), so the refusal is the handler's and not the gate's.
func edgeForgedRefused(got answer) bool {
	return edgeRefused(got, "REQUEST_INVALID") && strings.Contains(got.text("error_description"), "signature does not verify")
}

// edgeAuthorized is whether got is a device authorization the edge opened: 200 with a device
// code, a user code of the provider's shape, and the edge's own page (BROKER_EDGE_MACHINE_LOGIN_URL)
// as its verification_uri.
func edgeAuthorized(got answer, verificationURI string) bool {
	return got.status == http.StatusOK && got.text("device_code") != "" && userCodeShape.MatchString(got.text("user_code")) &&
		verificationURI != "" && got.text("verification_uri") == verificationURI
}

// edgeOutcome names got by its status and the error and code its body carries, never by the
// device code or user code it holds.
func edgeOutcome(got answer) string {
	return strings.TrimSpace(fmt.Sprintf("%d %s %s", got.status, got.text("error"), got.text("code")))
}

// tally is how many of answers had each outcome (edgeOutcome), in words, "none" for no answer.
func tally(answers []answer) string {
	counts := map[string]int{}
	for _, got := range answers {
		counts[edgeOutcome(got)]++
	}
	words := make([]string, 0, len(counts))
	for outcome, n := range counts {
		words = append(words, fmt.Sprintf("%d answered %s", n, outcome))
	}
	if len(words) == 0 {
		return "none"
	}
	return strings.Join(sortStrings(words), ", ")
}

// countOf is how many of answers hold.
func countOf(answers []answer, holds func(answer) bool) int {
	n := 0
	for _, got := range answers {
		if holds(got) {
			n++
		}
	}
	return n
}

// firstAnswer is answers' first, the zero answer for none.
func firstAnswer(answers []answer) answer {
	if len(answers) == 0 {
		return answer{}
	}
	return answers[0]
}

// tableState is one table of the candidate's database as a snapshot reads it: its row count, and
// the MD5 of its rows' text in order, "" for an empty table and for one whose content is not read.
type tableState struct {
	rows   int64
	digest string
}

func (s tableState) String() string {
	if s.digest == "" {
		return fmt.Sprintf("%d rows", s.rows)
	}
	return fmt.Sprintf("%d rows, md5 %s", s.rows, s.digest)
}

// servingTable is the serving clock's table (enroll.ServingClock): a serving broker moves its own
// row's beat every BROKER_SWEEP_SECONDS whatever any caller does, so a snapshot reads its row
// count and not its content.
const servingTable = "broker_serving"

// snapshotTables reads every table in the current schema of the database at databaseURL, the one
// the candidate broker writes (REVOCATION_PROBE_DATABASE_URL), in one read-only transaction: each
// table by its row count and the MD5 of its rows' text, as the edge's in-process test reads the
// broker's tables, and servingTable by its row count alone.
func snapshotTables(ctx context.Context, databaseURL string) (map[string]tableState, error) {
	if databaseURL == "" {
		return nil, errors.New("the script passed no REVOCATION_PROBE_DATABASE_URL")
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the candidate's database: %w", err)
	}
	defer conn.Close(ctx)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var schema string
	if err := tx.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		return nil, fmt.Errorf("read the current schema: %w", err)
	}
	listed, err := tx.Query(ctx, `select tablename from pg_tables where schemaname = $1 order by tablename`, schema)
	if err != nil {
		return nil, fmt.Errorf("list the tables of %s: %w", schema, err)
	}
	tables, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables of %s: %w", schema, err)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("the schema %s holds no tables", schema)
	}
	state := make(map[string]tableState, len(tables))
	for _, table := range tables {
		content := `coalesce(md5(string_agg(t::text, E'\n' order by t::text)), '')`
		if table == servingTable {
			content = `''`
		}
		var read tableState
		query := "select count(*), " + content + " from " + pgx.Identifier{schema, table}.Sanitize() + " as t"
		if err := tx.QueryRow(ctx, query).Scan(&read.rows, &read.digest); err != nil {
			return nil, fmt.Errorf("read the table %s: %w", table, err)
		}
		state[table] = read
	}
	return state, nil
}

// tables is a snapshot of the candidate's database: w.snapshot's where a test sets one, else
// snapshotTables' through REVOCATION_PROBE_DATABASE_URL.
func (w *tokensWorld) tables(ctx context.Context) (map[string]tableState, error) {
	if w.snapshot != nil {
		return w.snapshot(ctx)
	}
	return snapshotTables(ctx, w.o.databaseURL)
}

// changedTables names, in name order, each table whose state differs between before and after or
// that only one of them holds, with both states.
func changedTables(before, after map[string]tableState) []string {
	var changed []string
	for table, was := range before {
		if now, ok := after[table]; !ok {
			changed = append(changed, fmt.Sprintf("%s (%s -> absent)", table, was))
		} else if now != was {
			changed = append(changed, fmt.Sprintf("%s (%s -> %s)", table, was, now))
		}
	}
	for table, now := range after {
		if _, ok := before[table]; !ok {
			changed = append(changed, fmt.Sprintf("%s (absent -> %s)", table, now))
		}
	}
	return sortStrings(changed)
}

// edgeCaller sends the edge rows' device authorizations to a broker's edge, and remembers every
// jti they carried, so a row can say that each of its requests carried one no request before it
// did: each request object is signed apart, by a key of its own (deviceForm).
type edgeCaller struct {
	b    *broker
	jtis map[string]bool
}

// send signs a fresh request object of a machine login of edgeHost for who, signed for the
// address the edge's callers name (BROKER_EDGE_URL), corrupts its signature when corrupt
// (corruptSignature), and posts it from client. It answers the edge's answer and whether the
// object's jti was non-empty and new.
func (c *edgeCaller) send(ctx context.Context, client, who string, corrupt bool) (answer, bool, error) {
	key, err := proof.NewKey()
	if err != nil {
		return answer{}, false, err
	}
	form, err := deviceForm(key, c.b.edgeURL, who, edgeHost)
	if err != nil {
		return answer{}, false, err
	}
	if corrupt {
		corrupted, err := corruptSignature(form.Get("request"))
		if err != nil {
			return answer{}, false, err
		}
		form.Set("request", corrupted)
	}
	jti := proofJTI(form.Get("request"))
	fresh := jti != "" && !c.jtis[jti]
	c.jtis[jti] = true
	got, err := c.b.edgeDeviceAuthorization(ctx, client, form)
	return got, fresh, err
}

// burst sends n requests for who from client, each corrupted when corrupt, and answers their
// answers and how many carried a fresh jti. It stops at the first request that could not be sent.
func (c *edgeCaller) burst(ctx context.Context, client, who string, corrupt bool, n int) ([]answer, int, error) {
	answers, fresh := make([]answer, 0, n), 0
	for range n {
		got, isFresh, err := c.send(ctx, client, who, corrupt)
		if err != nil {
			return answers, fresh, err
		}
		answers = append(answers, got)
		if isFresh {
			fresh++
		}
	}
	return answers, fresh, nil
}

// edgeTrial is what one step of an edge row observed between two snapshots of the candidate's
// tables: each answer, how many requests carried a fresh jti, the two snapshots and the tables
// that changed between them.
type edgeTrial struct {
	answers       []answer
	fresh         int
	before, after map[string]tableState
	changed       []string
	err           error
}

// aroundTables snapshots the candidate's tables right before and right after send.
func (w *tokensWorld) aroundTables(ctx context.Context, send func() ([]answer, int, error)) edgeTrial {
	var t edgeTrial
	if t.before, t.err = w.tables(ctx); t.err != nil {
		return t
	}
	if t.answers, t.fresh, t.err = send(); t.err != nil {
		return t
	}
	if t.after, t.err = w.tables(ctx); t.err == nil {
		t.changed = changedTables(t.before, t.after)
	}
	return t
}

// rose is how many rows table gained between the trial's two snapshots.
func (t edgeTrial) rose(table string) int64 {
	return t.after[table].rows - t.before[table].rows
}

// edgeRows drives the candidate's edge: POST /v1/oauth/device_authorization on the listener
// BROKER_EDGE_LISTEN_ADDR binds, with otherwise valid compact request objects signed for
// BROKER_EDGE_URL, each of a key and a jti of its own, each forwarded as the edge's load balancer
// forwards a request (edgeForwardedFor). The edge's gate reads the login_hint with the compact
// parse alone (record.ClaimedLoginHint) and refuses a person of the Workspace (ada, on
// BROKER_SIGNIN_DOMAIN) EDGE_WORKSPACE_LOGIN before any bucket is spent or any row is written, a
// request whose signature is corrupted among them. The hint authenticates nobody, so a corrupted
// outside-Workspace request passes the gate to the device handler, whose full verification
// refuses it with nothing written, and a valid one reaches the device-authorization flow. Each
// table check reads every table of the candidate's database right before and right after the
// requests it judges (snapshotTables).
func (w *tokensWorld) edgeRows(ctx context.Context) {
	b := w.candidate
	caller := &edgeCaller{b: b, jtis: map[string]bool{}}
	n := edgeBurst + 1
	unchanged := fmt.Sprintf("no table of the candidate's database changes (%s compared by its row count, the rest by row count and content)", servingTable)
	workspaceDetail := func(t edgeTrial) map[string]any {
		return map[string]any{"client": edgeWorkspaceClient, "login_hint": ada, "requests": n, "fresh_jtis": t.fresh,
			"answers": tally(t.answers), "changed_tables": t.changed}
	}

	corrupt := w.aroundTables(ctx, func() ([]answer, int, error) { return caller.burst(ctx, edgeWorkspaceClient, ada, true, n) })
	w.rep.check("tokens.edge.workspace-corrupt",
		corrupt.err == nil && countOf(corrupt.answers, edgeWorkspaceRefused) == n && corrupt.fresh == n && len(corrupt.changed) == 0,
		fmt.Sprintf("%d compact requests for %s, the Workspace's, each with its signature corrupted and a jti of its own, sent from one client (%s) to the edge's device route, all answer 400 invalid_request EDGE_WORKSPACE_LOGIN, never REQUEST_INVALID nor 429 RATE_LIMITED, before any bucket is spent; %s", n, ada, edgeWorkspaceClient, unchanged),
		fmt.Sprintf("%s; %d fresh jtis of %d; tables changed: [%s] %s", tally(corrupt.answers), corrupt.fresh, n, strings.Join(corrupt.changed, "; "), errText(corrupt.err)),
		workspaceDetail(corrupt))

	valid := w.aroundTables(ctx, func() ([]answer, int, error) { return caller.burst(ctx, edgeWorkspaceClient, ada, false, n) })
	// The same client's whole burst after both Workspace rows, each request for an outside person
	// of its own, so no person's own bucket is spent twice: a Workspace refusal that spent the
	// address's bucket leaves fewer than edgeBurst of these served.
	var after []answer
	afterFresh := 0
	errAfter := valid.err
	for i := range edgeBurst {
		if errAfter != nil {
			break
		}
		var got answer
		var fresh bool
		if got, fresh, errAfter = caller.send(ctx, edgeWorkspaceClient, fmt.Sprintf("after-refusal-%d@outside.example", i), false); errAfter == nil {
			after = append(after, got)
			if fresh {
				afterFresh++
			}
		}
	}
	served := countOf(after, func(got answer) bool { return edgeAuthorized(got, b.edgeLoginURL) })
	detail := workspaceDetail(valid)
	detail["after_burst"] = map[string]any{"requests": edgeBurst, "served": served, "fresh_jtis": afterFresh, "answers": tally(after)}
	w.rep.check("tokens.edge.workspace-valid",
		errAfter == nil && countOf(valid.answers, edgeWorkspaceRefused) == n && valid.fresh == n && len(valid.changed) == 0 &&
			served == edgeBurst && afterFresh == edgeBurst,
		fmt.Sprintf("%d valid compact requests for %s from the same client (%s) all answer 400 invalid_request EDGE_WORKSPACE_LOGIN, and %s; then %d valid requests from that client, each for an outside person of its own, all answer 200 with a device code, a user code and the edge's verification_uri %s: neither Workspace row spent the address's bucket", n, ada, edgeWorkspaceClient, unchanged, edgeBurst, b.edgeLoginURL),
		fmt.Sprintf("%s; %d fresh jtis of %d; tables changed: [%s]; then the %d outside requests: %s, %d served as device authorizations; %s",
			tally(valid.answers), valid.fresh, n, strings.Join(valid.changed, "; "), edgeBurst, tally(after), served, errText(errAfter)),
		detail)

	const forgedPerson, validPerson = "forged@outside.example", "valid@outside.example"
	forged := w.aroundTables(ctx, func() ([]answer, int, error) { return caller.burst(ctx, edgeOutsideClient, forgedPerson, true, 1) })
	got := firstAnswer(forged.answers)
	w.rep.check("tokens.edge.outside-forged",
		forged.err == nil && edgeForgedRefused(got) && forged.fresh == 1 && len(forged.changed) == 0,
		fmt.Sprintf("a compact request for %s, outside the Workspace, with its signature corrupted and a fresh jti, sent from another client (%s), passes the edge's gate and fails the device handler's full verification: 400 invalid_request REQUEST_INVALID, its description \"signature does not verify\", not EDGE_WORKSPACE_LOGIN; read right before and right after it, %s, so it creates no device authorization, credential or other authority state", forgedPerson, edgeOutsideClient, unchanged),
		fmt.Sprintf("it answered %s (%q); fresh jti %t; tables changed: [%s] %s", edgeOutcome(got), got.text("error_description"), forged.fresh == 1, strings.Join(forged.changed, "; "), errText(forged.err)),
		map[string]any{"client": edgeOutsideClient, "login_hint": forgedPerson, "answer": edgeOutcome(got), "changed_tables": forged.changed})

	opened := w.aroundTables(ctx, func() ([]answer, int, error) { return caller.burst(ctx, edgeOutsideClient, validPerson, false, 1) })
	got = firstAnswer(opened.answers)
	requests, codes := opened.rose("credential_requests"), opened.rose("oauth_device_codes")
	w.rep.check("tokens.edge.outside-valid",
		opened.err == nil && edgeAuthorized(got, b.edgeLoginURL) && opened.fresh == 1 && requests == 1 && codes == 1,
		fmt.Sprintf("a valid compact request for %s from that client (%s) reaches the device-authorization flow: 200 with a device code, a user code of the provider's shape and the edge's verification_uri %s, and the candidate's database records the login, credential_requests and oauth_device_codes each one row more", validPerson, edgeOutsideClient, b.edgeLoginURL),
		fmt.Sprintf("it answered %s with a device code %t, a user code of the provider's shape %t and verification_uri %q; credential_requests rose by %d and oauth_device_codes by %d; fresh jti %t; %s",
			edgeOutcome(got), got.text("device_code") != "", userCodeShape.MatchString(got.text("user_code")), got.text("verification_uri"), requests, codes, opened.fresh == 1, errText(opened.err)),
		map[string]any{"client": edgeOutsideClient, "login_hint": validPerson, "answer": edgeOutcome(got),
			"credential_requests_rose": requests, "oauth_device_codes_rose": codes})
}

// --- Typed principals: a person's pod and a service's pod, through the real flows --------------------

// principalOutcomes is each request's state and each pod's operator, as one broker answers them.
func (w *tokensWorld) principalOutcomes(ctx context.Context, b *broker) (map[string]string, error) {
	serviceUID, personUID := newPodUID("service-worker"), newPodUID("ada-operator")
	service, err := b.logInAndEnroll(ctx, "service-pod", serviceName, w.iss.mint(serviceLoginAccount, brokerAudience, ""),
		serviceUID, w.iss.mint(servicePodAccount, brokerAudience, serviceUID))
	if err != nil {
		return nil, err
	}
	person, err := b.logInAndEnroll(ctx, "ada-pod", personService, w.iss.mint(adaOperatorAccount, brokerAudience, personUID),
		personUID, w.iss.mint(adaOperatorAccount, brokerAudience, personUID))
	if err != nil {
		return nil, err
	}
	outcomes := map[string]string{}
	for _, p := range []pod{person, service} {
		for _, name := range []string{"ADA_AGENT_TOKEN", "ADA_HUMAN_KEY", "SERVICE_TOKEN"} {
			reply, err := b.ask(ctx, p, name)
			if err != nil {
				return nil, err
			}
			outcomes[p.name+" "+name] = reply.State
		}
		operator, err := b.operator(ctx, p)
		if err != nil {
			return nil, err
		}
		outcomes[p.name+" operator"] = operator
	}
	return outcomes, nil
}

func (w *tokensWorld) principalRows(ctx context.Context) {
	expected := map[string]string{
		"ada-pod ADA_AGENT_TOKEN": "granted", "ada-pod ADA_HUMAN_KEY": "pending", "ada-pod SERVICE_TOKEN": "denied", "ada-pod operator": ada,
		"service-pod SERVICE_TOKEN": "granted", "service-pod ADA_AGENT_TOKEN": "pending", "service-pod ADA_HUMAN_KEY": "pending", "service-pod operator": "",
	}
	candidate, errCandidate := w.principalOutcomes(ctx, w.candidate)
	matches := func(prefix string) (bool, string) {
		var seen []string
		ok := errCandidate == nil
		for key, want := range expected {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			seen = append(seen, fmt.Sprintf("%s=%q", key, candidate[key]))
			if candidate[key] != want {
				ok = false
			}
		}
		return ok, strings.Join(sortStrings(seen), ", ")
	}
	ok, seen := matches("ada-pod ")
	w.rep.check("tokens.principal.person", ok,
		"the pod BROKER_POD_OPERATORS maps to ada acts for ada: her agent-tier secret granted, her human-tier one pending, the service's denied, and its enrollment names ada",
		fmt.Sprintf("%s %s", seen, errText(errCandidate)), map[string]any{"outcomes": candidate})
	ok, seen = matches("service-pod ")
	w.rep.check("tokens.principal.workload", ok,
		"the pod BROKER_SERVICES binds acts for its service: the service's secret granted, ada's pending for ada, and its enrollment names no person",
		fmt.Sprintf("%s %s", seen, errText(errCandidate)), nil)
	baseline, errBaseline := w.principalOutcomes(ctx, w.baseline)
	same := errCandidate == nil && errBaseline == nil && len(baseline) == len(candidate)
	var differ []string
	for key, value := range candidate {
		if baseline[key] != value {
			same = false
			differ = append(differ, fmt.Sprintf("%s: candidate %q, baseline %q", key, value, baseline[key]))
		}
	}
	w.rep.check("tokens.principal.baseline-parity", same,
		"the same flows on the baseline broker give the same authorization outcomes: typed normalization changed none",
		fmt.Sprintf("%d outcomes compared, differing: [%s] %s", len(candidate), strings.Join(sortStrings(differ), "; "), errText(errBaseline)), nil)
}

// --- Send-time validity ------------------------------------------------------------------------------

// validityRow revokes a token while a verifier admits it every 100 ms, each answer delayed by
// delay after the broker gave it and one live answer held in flight until the revocation has
// answered, with the broker's clock a second ahead.
func (w *tokensWorld) validityRow(ctx context.Context, delay time.Duration) {
	id := "tokens.validity.delay-" + strconv.FormatFloat(delay.Seconds(), 'f', -1, 64) + "s"
	expected := "the revoked token is last admitted at most 10 s after the revocation was sent, the answer in flight across the commit is kept until its send plus valid_for and no longer, every admission comes before its answer's send plus valid_for, and the kept token is still admitted 12 s after"
	revoked, errRevoked := w.adaToken(ctx)
	kept, errKept := w.adaToken(ctx)
	if errRevoked != nil || errKept != nil {
		w.rep.add(id, false, expected, "the two tokens could not be exchanged: "+errText(errRevoked)+" "+errText(errKept), nil)
		return
	}
	transport := newHolderTransport()
	transport.track(revoked)
	transport.track(kept)
	transport.setDelay(delay)
	v, err := newVerifier(w.candidate.base, w.apiToken, transport, 10*time.Second)
	if err != nil {
		w.rep.add(id, false, expected, "the verifier could not be built: "+err.Error(), nil)
		return
	}
	probeCtx, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	onRevoked, onKept := verifierProbe(v, w.key, revoked), verifierProbe(v, w.key, kept)
	running.Add(2)
	go onRevoked.run(probeCtx, &running)
	go onKept.run(probeCtx, &running)
	stopped := false
	halt := func() {
		if !stopped {
			stopped = true
			stop()
			running.Wait()
		}
	}
	defer halt()
	if !until(ctx, 40*time.Second, 50*time.Millisecond, func() bool {
		return onRevoked.admittedSince(time.Time{}) && onKept.admittedSince(time.Time{})
	}) {
		w.rep.add(id, false, expected, "the verifier never admitted both tokens before the revocation", nil)
		return
	}
	armed := transport.hold(introspectionOf(revoked))
	var inFlight flight
	select {
	case inFlight = <-armed.written:
	case <-time.After(30 * time.Second):
		w.rep.add(id, false, expected, "the verifier sent no second introspection of the revoked token within 30 s", nil)
		return
	}
	revokeSent := time.Now()
	errRevoke := w.candidate.revoke(ctx, revoked, oauthwire.ExchangeClientID, w.apiToken)
	revokeAnswered := time.Now()
	close(armed.release)
	until(ctx, 30*time.Second, 100*time.Millisecond, func() bool {
		return time.Since(revokeSent) > revocationBound+3*time.Second && onKept.admittedSince(revokeSent.Add(12*time.Second))
	})
	halt()
	last, found := onRevoked.lastAdmission()
	lastWords, lastSeconds := lastAdmissionReport(last, found, revokeSent)
	keptInFlight := false
	for _, d := range onRevoked.decisions() {
		if d.admitted && d.decided.After(revokeAnswered) {
			keptInFlight = true
		}
	}
	late := append(outsideItsWindow(onRevoked.decisions(), transport.flightsOf(revoked), windowSlack),
		outsideItsWindow(onKept.decisions(), transport.flightsOf(kept), windowSlack)...)
	keptLater := onKept.admittedSince(revokeSent.Add(12 * time.Second))
	validFor := time.Duration(0)
	for _, f := range transport.flightsOf(kept) {
		if f.hasValid && f.validFor > validFor {
			validFor = f.validFor
		}
	}
	w.rep.check(id, errRevoke == nil && inFlight.active && found && last.decided.Sub(revokeSent) <= revocationBound && keptInFlight && len(late) == 0 && keptLater, expected,
		fmt.Sprintf("each answer delayed %s, the broker's clock 1 s ahead, valid_for %s: for the revoked token, %s (the revocation answered after %.3f s: %s); the answer in flight across the commit admitted after it: %t; admissions past their answer's send plus valid_for: %d; the kept token admitted 12 s after: %t",
			delay, validFor, lastWords, revokeAnswered.Sub(revokeSent).Seconds(), errText(errRevoke), keptInFlight, len(late), keptLater),
		map[string]any{"delay_seconds": delay.Seconds(), "last_admission_seconds": lastSeconds, "late_admissions": len(late),
			"valid_for_seconds": validFor.Seconds(), "broker_clock_ahead_seconds": 1})
}

// burst has n requests on token arrive at once at a verifier of transport, each introspection
// bounded by window, and answers each one's decision and error.
func (w *tokensWorld) burst(ctx context.Context, transport *holderTransport, window time.Duration, token string, n int) ([]decision, []error, error) {
	v, err := newVerifier(w.candidate.base, w.apiToken, transport, window)
	if err != nil {
		return nil, nil, err
	}
	decisions, errs := make([]decision, n), make([]error, n)
	var done sync.WaitGroup
	for i := range n {
		done.Add(1)
		go func() {
			defer done.Done()
			started := time.Now()
			_, errs[i] = verify(ctx, v, w.key, token)
			decisions[i] = decision{started: started, decided: time.Now(), admitted: errs[i] == nil}
		}()
	}
	done.Wait()
	return decisions, errs, nil
}

// waitersRow has eight requests arrive at once for a token no answer is held for, its one
// introspection delayed 3 s: they share one flight and all are held to its send plus valid_for.
func (w *tokensWorld) waitersRow(ctx context.Context) {
	const waiters = 8
	expected := "eight requests arriving at once on a cold token share one introspection, and each is admitted before that introspection's send plus valid_for"
	token, err := w.adaToken(ctx)
	transport := newHolderTransport()
	var decisions []decision
	var errs []error
	if err == nil {
		transport.track(token)
		transport.setDelay(3 * time.Second)
		decisions, errs, err = w.burst(ctx, transport, 10*time.Second, token, waiters)
	}
	flights := transport.flightsOf(token)
	admitted := 0
	for _, e := range errs {
		if e == nil {
			admitted++
		}
	}
	late := outsideItsWindow(decisions, flights, windowSlack)
	w.rep.check("tokens.validity.waiters", err == nil && len(flights) == 1 && admitted == waiters && len(late) == 0, expected,
		fmt.Sprintf("%d requests made %d introspection(s) and %d were admitted; %d admitted past send plus valid_for %s", waiters, len(flights), admitted, len(late), errText(err)),
		map[string]any{"introspections": len(flights), "admitted": admitted})
}

const exhaustedDelay = 9 * time.Second

// exhaustedRow delays the one introspection of a cold token past its valid_for: the request that
// opened the flight and every waiter are refused because that answer ran out, and none is admitted.
func (w *tokensWorld) exhaustedRow(ctx context.Context) {
	const waiters = 4
	expected := "an answer that carried valid_for and arrives after its send plus valid_for admits neither the request that opened its flight nor any waiter: each is refused as the broker unreachable because the answer ran out"
	token, err := w.adaToken(ctx)
	transport := newHolderTransport()
	var errs []error
	if err == nil {
		transport.track(token)
		transport.setDelay(exhaustedDelay)
		_, errs, err = w.burst(ctx, transport, 15*time.Second, token, waiters)
	}
	o := exhaustedOf(transport.flightsOf(token), errs)
	w.rep.check("tokens.validity.exhausted", err == nil && o.passed(waiters), expected,
		fmt.Sprintf("a live answer delayed %s (%d introspection, live %t, carried valid_for %t): %d of %d requests refused as the broker unreachable, %d of them because the answer ran out %s",
			exhaustedDelay, o.introspections, o.live, o.carried, o.unreachable, waiters, o.ranOut, errText(err)),
		map[string]any{"refused_unreachable": o.unreachable, "refused_ran_out": o.ranOut, "carried_valid_for": o.carried})
}

type exhaustedOutcome struct {
	introspections, unreachable, ranOut int
	live, carried                       bool
}

func exhaustedOf(flights []flight, errs []error) exhaustedOutcome {
	o := exhaustedOutcome{introspections: len(flights)}
	if len(flights) == 1 {
		o.live, o.carried = flights[0].active, flights[0].hasValid
	}
	for _, e := range errs {
		if errUnreachable(e) {
			o.unreachable++
		}
		if ranOutRefusal(e) {
			o.ranOut++
		}
	}
	return o
}

func (o exhaustedOutcome) passed(waiters int) bool {
	return o.live && o.carried && o.ranOut == waiters
}

// cacheExpiryRow probes one live token every 100 ms for 18 s: its answer is kept until its send
// plus valid_for and then asked again, and every probe is admitted.
func (w *tokensWorld) cacheExpiryRow(ctx context.Context) {
	expected := "a live token probed every 100 ms for 18 s is introspected again each time its answer's send plus valid_for passes, and every probe is admitted"
	token, err := w.adaToken(ctx)
	transport := newHolderTransport()
	var onToken *prober
	if err == nil {
		transport.track(token)
		var v *ciphertoken.Verifier
		v, err = newVerifier(w.candidate.base, w.apiToken, transport, 10*time.Second)
		if err == nil {
			onToken = verifierProbe(v, w.key, token)
			probeCtx, stop := context.WithTimeout(ctx, 18*time.Second)
			var running sync.WaitGroup
			running.Add(1)
			go onToken.run(probeCtx, &running)
			running.Wait()
			stop()
		}
	}
	if err != nil {
		w.rep.add("tokens.validity.cache-expiry", false, expected, err.Error(), nil)
		return
	}
	decisions := onToken.decisions()
	refused := 0
	for _, d := range decisions {
		if !d.admitted {
			refused++
		}
	}
	flights := transport.flightsOf(token)
	late := outsideItsWindow(decisions, flights, windowSlack)
	w.rep.check("tokens.validity.cache-expiry", len(flights) >= 2 && len(flights) <= 4 && refused == 0 && len(late) == 0, expected,
		fmt.Sprintf("%d probes, %d introspections, %d refused, %d admitted past send plus valid_for", len(decisions), len(flights), refused, len(late)),
		map[string]any{"probes": len(decisions), "introspections": len(flights)})
}

// --- Introspection's own bucket ------------------------------------------------------------------

// introspectionBurst is the burst of the introspection bucket of one source address, 22,400
// requests. It is written here, not read from the code under test (api.DefaultIntrospectionLimit),
// so a broker whose limit changed fails tokens.bucket.drained or tokens.bucket.bounded.
const introspectionBurst = 22400

// introspectionRate is the rate the introspection bucket of one source address refills at, 2,800
// requests a second. It is written here, not read from the code under test
// (api.DefaultIntrospectionLimit), so a broker whose limit changed fails tokens.bucket.bounded.
const introspectionRate = 2800

// The answers the approval and sign-in controls are held to: each route's own success to a caller
// it serves, from an address whose introspection bucket is dry. GET /v1/pending naming an approver
// lists that approver's records, POST /v1/machine-logins/lookup finds a pending machine login by its
// code, an unsigned browser's GET of a record's page is sent to sign in, and GET /signin/status
// reports the sign-in.
const (
	pendingControlStatus = http.StatusOK
	lookupControlStatus  = http.StatusOK
	pageControlStatus    = http.StatusFound
	signInControlStatus  = http.StatusOK
)

// approvalControlsAnswered is whether the approval routes and page answered as a caller they serve
// is answered, not merely with no 429: a 400, 401, 403 or 404 there is no use of the route.
func approvalControlsAnswered(pending, lookup, page int) bool {
	return pending == pendingControlStatus && lookup == lookupControlStatus && page == pageControlStatus
}

// drainOverBound holds a drain's 200s to its bucket from above. Each arrival is the time a 200
// came back, counted from the first request's send: a bucket that allows burst requests at once
// and refills at rate a second has allowed at most burst + rate*a requests by a time a after that
// send, so by the i-th 200 (1-based, in order of arrival) at a_i at most burst + rate*a_i requests
// were answered 200. It sorts arrivals in place and answers the largest excess of the count over
// that bound, i - (burst + rate*a_i), with the i and a_i it occurs at, and the number of arrivals.
// Of equal arrivals the last carries the full count, so checking each index in order is the
// strict count; of equal excesses the first is answered. With no arrivals every answer is zero.
func drainOverBound(arrivals []time.Duration, burst int, rate float64) (worst float64, index int, at time.Duration, count int) {
	slices.Sort(arrivals)
	for i, a := range arrivals {
		excess := float64(i+1) - (float64(burst) + rate*a.Seconds())
		if i == 0 || excess > worst {
			worst, index, at = excess, i+1, a
		}
	}
	return worst, index, at, len(arrivals)
}

// bucketRows drains the introspection bucket of drainAddress, and goes on draining it while the
// approval and sign-in controls are sent from the same address, so the bucket is still dry when
// each control arrives: the drain's answers that came while the controls were in flight are
// counted, and the controls' rows require one of them to be 429. Every 200 the drain is answered,
// those that came while the controls were in flight among them, is also held to the bucket from
// above (drainOverBound).
func (w *tokensWorld) bucketRows(ctx context.Context) {
	b := w.candidate
	from := http.Header{"X-Forwarded-For": {drainAddress}}
	// The lookup control's code is a pending machine login's, opened before the drain from the
	// probe's own address, which spends nothing of drainAddress's buckets.
	login, errLogin := b.authorize(ctx, ada, "revocation-bucket-host")
	drainCtx, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	// The first 429 can come no earlier than the bucket's burst less the requests in flight at
	// once: each sender takes its number before it sends, so up to drainWorkers of them can be
	// numbered before the request that empties the bucket is answered.
	const drainWorkers = 64
	floor := introspectionBurst - drainWorkers
	var mu sync.Mutex
	sent, first429, failures := 0, 0, 0
	// t0 is the first request's send, read under mu as its number is taken, so every later send
	// comes after it; arrivals holds the arrival of each 200 the drain is answered, counted from t0.
	var t0 time.Time
	arrivals := make([]time.Duration, 0, introspectionBurst)
	// controlsOn is set while the controls are in flight; during429 and duringOther count the
	// drain's answers that arrived then, 429 and anything else.
	controlsOn, during429, duringOther := false, 0, 0
	dry, controlsDone := make(chan struct{}), make(chan struct{})
	var dryOnce sync.Once
	started := time.Now()
	var workers sync.WaitGroup
	for range drainWorkers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for drainCtx.Err() == nil {
				mu.Lock()
				select {
				case <-controlsDone:
					mu.Unlock()
					return
				default:
				}
				if first429 == 0 && sent >= 60000 {
					mu.Unlock()
					return
				}
				sent++
				n := sent
				if n == 1 {
					t0 = time.Now()
				}
				first := t0
				mu.Unlock()
				got, err := b.postForm(drainCtx, ciphertoken.IntrospectPath, url.Values{"token": {"drain-" + strconv.Itoa(n)}}, w.apiToken, from)
				arrived := time.Since(first)
				refused := err == nil && got.status == http.StatusTooManyRequests
				mu.Lock()
				switch {
				case err != nil:
					failures++
				case refused && (first429 == 0 || n < first429):
					first429 = n
				}
				if err == nil && got.status == http.StatusOK {
					arrivals = append(arrivals, arrived)
				}
				if controlsOn {
					if refused {
						during429++
					} else {
						duringOther++
					}
				}
				mu.Unlock()
				if refused {
					dryOnce.Do(func() { close(dry) })
				}
			}
		}()
	}
	finished := make(chan struct{})
	go func() {
		workers.Wait()
		close(finished)
	}()
	select {
	case <-dry:
	case <-finished:
	}
	drained := time.Since(started)

	noRedirect := &http.Client{Timeout: 10 * time.Second, Transport: b.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	statusOf := func(method, path, bearer string, body []byte) int {
		request, err := http.NewRequestWithContext(drainCtx, method, b.base+path, bytes.NewReader(body))
		if err != nil {
			return 0
		}
		request.Header.Set("X-Forwarded-For", drainAddress)
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := noRedirect.Do(request)
		if err != nil {
			return 0
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	lookupBody, _ := json.Marshal(map[string]string{"code": login.userCode})
	mu.Lock()
	controlsOn = true
	mu.Unlock()
	pending := statusOf(http.MethodGet, "/v1/pending?approver="+url.QueryEscape(ada), w.apiToken, nil)
	lookup := statusOf(http.MethodPost, "/v1/machine-logins/lookup", w.apiToken, lookupBody)
	page := statusOf(http.MethodGet, "/approve/"+strings.Repeat("0", 64), "", nil)
	signin := statusOf(http.MethodGet, "/signin/status", "", nil)
	mu.Lock()
	controlsOn = false
	stillDry, alsoAnswered := during429, duringOther
	mu.Unlock()
	close(controlsDone)
	<-finished

	mu.Lock()
	drainSent, drainFirst429, drainFailures, drainOK := sent, first429, failures, arrivals
	mu.Unlock()
	w.rep.check("tokens.bucket.drained", drainFirst429 >= floor,
		fmt.Sprintf("introspections from one source address run their own bucket dry (429) only past the literal burst of %d: the first 429 answers request %d or later (the burst less the %d concurrent senders)", introspectionBurst, floor, drainWorkers),
		fmt.Sprintf("%d introspections from %s in %.1f s, until the controls had been answered; the first 429 answered request %d, %.1f s in; %d failed to send", drainSent, drainAddress, time.Since(started).Seconds(), drainFirst429, drained.Seconds(), drainFailures),
		map[string]any{"sent": drainSent, "first_429": drainFirst429, "burst": introspectionBurst, "floor": floor})

	worst, worstIndex, worstAt, okCount := drainOverBound(drainOK, introspectionBurst, introspectionRate)
	bounded := fmt.Sprintf("0 drain responses from %s were 200; no 200 arrived, so the last-200 span and worst excess have no value or position", drainAddress)
	var span time.Duration
	if okCount > 0 {
		span = drainOK[len(drainOK)-1]
		margin := fmt.Sprintf("the smallest headroom, the bound less the count, was %.1f", -worst)
		if worst > 0 {
			margin = fmt.Sprintf("the largest excess of the count over the bound was %.1f", worst)
		}
		bounded = fmt.Sprintf("%d of the drain's answers from %s were 200, the last %.3f s after the first request's send; %s, at 200 number %d, %.3f s in", okCount, drainAddress, span.Seconds(), margin, worstIndex, worstAt.Seconds())
	}
	w.rep.check("tokens.bucket.bounded", okCount > 0 && worst <= 0,
		fmt.Sprintf("introspections from one source address, %d senders at once, are answered 200 within their bucket from above: up to each 200's arrival, the 200s number at most the literal burst of %d plus %d for each second from the first request's send to that arrival, and at least one 200 arrives", drainWorkers, introspectionBurst, introspectionRate),
		bounded,
		map[string]any{"count": okCount, "worst_excess": worst, "at_index": worstIndex, "at_seconds": worstAt.Seconds(), "span_seconds": span.Seconds(), "burst": introspectionBurst, "rate": introspectionRate})

	during := fmt.Sprintf("while the controls were in flight the drain from %s went on: %d of its answers were 429 and %d were not", drainAddress, stillDry, alsoAnswered)
	w.rep.check("tokens.bucket.approval-control", errLogin == nil && approvalControlsAnswered(pending, lookup, page) && stillDry > 0,
		fmt.Sprintf("from the address whose introspection bucket the drain keeps dry, with at least one of the drain's answers a 429 while the controls are in flight, GET /v1/pending?approver=<ada> answers %d, POST /v1/machine-logins/lookup of a pending machine login's code %d, and an unsigned GET /approve/<record> %d to sign in", pendingControlStatus, lookupControlStatus, pageControlStatus),
		fmt.Sprintf("from %s: GET /v1/pending %d, POST /v1/machine-logins/lookup %d (the login: %s), GET /approve/<record> %d; %s", drainAddress, pending, lookup, errText(errLogin), page, during), nil)
	w.rep.check("tokens.bucket.signin-control", signin == signInControlStatus && stillDry > 0,
		fmt.Sprintf("from that address, with the drain still answered 429, GET /signin/status answers %d", signInControlStatus),
		fmt.Sprintf("GET /signin/status from %s answered %d; %s", drainAddress, signin, during), nil)
}

// --- The batch route -----------------------------------------------------------------------------

func (w *tokensWorld) batchRows(ctx context.Context, leeToken string) {
	b := w.candidate
	expected := "one 200 with one item per position in order: ada's live answer, not held, with a not_held_until still ahead, the revoked token's and the unknown string's inactive answers, the same answer as ada's at the duplicate, lee's live answer, not held and with no not_held_until key (the stand answers lee not held with no deadline), and the job's live answer, each item one of answer or error, and no token echoed; the scalar route answers lee's token 200 the same way"
	adaLive, err := w.adaToken(ctx)
	revoked := ""
	if err == nil {
		if revoked, err = w.adaToken(ctx); err == nil {
			err = b.revoke(ctx, revoked, oauthwire.ExchangeClientID, w.apiToken)
		}
	}
	job := ""
	if err == nil {
		form := exchangeForm(w.iss.mint(jobAccount, exchangeAudience, w.jobUID), "")
		form.Del("session")
		job, err = b.exchange(ctx, w.key, form, "")
	}
	if err != nil {
		w.rep.add("tokens.batch.mixed", false, expected, "the batch's tokens could not be made: "+err.Error(), nil)
		w.rep.add("tokens.batch.duplicates", false, "the duplicate position is answered as the first", "not reached", nil)
	} else {
		garbage := "not-a-broker-token-" + randomText(8)
		positions := []string{adaLive, revoked, garbage, adaLive, leeToken, job}
		got, read, err := b.batch(ctx, positions, w.apiToken)
		items := read.Results
		one := len(items) == len(positions)
		for _, item := range items {
			if (item.Answer == nil) == (item.Error == nil) {
				one = false
			}
		}
		echoed := false
		for _, token := range positions {
			if bytes.Contains(got.body, []byte(token)) {
				echoed = true
			}
		}
		answerAt := func(i int) *oauthwire.Introspection {
			if i < len(items) {
				return items[i].Answer
			}
			return nil
		}
		errorAt := func(i int) *oauthwire.IntrospectionBatchError {
			if i < len(items) {
				return items[i].Error
			}
			return nil
		}
		live := func(i int) bool { a := answerAt(i); return a != nil && a.Active }
		inactive := func(i int) bool { a := answerAt(i); return a != nil && !a.Active }
		served := func(a *oauthwire.Introspection) bool {
			return a != nil && a.Active && !a.Held && a.NotHeldUntil == 0 && a.Session == w.leeSession
		}
		// lee's answer on each route, the batch item and the scalar route on the same stack, is
		// checked against what the stand's answer makes it; the observation says whether one route
		// or both differ.
		scalarStatus, scalarAnswer, scalarGot, scalarErr := b.introspect(ctx, leeToken, w.apiToken)
		scalar := fmt.Sprintf("%d %s", scalarStatus, scalarGot.code())
		if scalarStatus == http.StatusOK {
			scalar = fmt.Sprintf("200 active=%t held=%t not_held_until=%d", scalarAnswer.Active, scalarAnswer.Held, scalarAnswer.NotHeldUntil)
		}
		// The typed field reads 0 for an omitted key, an explicit 0 and null alike; the wire leaves
		// the key out of a not-held answer with no deadline, so each route's raw answer is read too.
		scalarHasKey := true
		var scalarRaw map[string]any
		if json.Unmarshal(scalarGot.body, &scalarRaw) == nil && scalarRaw != nil {
			_, scalarHasKey = scalarRaw["not_held_until"]
		}
		batchHasKey := true
		var raw struct {
			Results []struct {
				Answer map[string]any `json:"answer"`
			} `json:"results"`
		}
		if json.Unmarshal(got.body, &raw) == nil && len(raw.Results) > 4 && raw.Results[4].Answer != nil {
			_, batchHasKey = raw.Results[4].Answer["not_held_until"]
		}
		leeServed := served(answerAt(4)) && errorAt(4) == nil && !batchHasKey
		scalarServed := scalarErr == nil && scalarStatus == http.StatusOK && served(&scalarAnswer) && !scalarHasKey
		verdict := ""
		switch {
		case scalarServed && !leeServed:
			verdict = "; the scalar route serves lee and the batch does not: the batch path's defect"
		case leeServed && !scalarServed:
			verdict = "; the batch serves lee and the scalar route does not: the scalar path's defect"
		case !scalarServed && !leeServed:
			verdict = "; neither route returned lee's expected answer: the stack did not serve Dispatch's not-held answer with no deadline"
		}
		service := answerAt(5)
		described := make([]string, len(items))
		for i, item := range items {
			switch {
			case item.Answer != nil:
				described[i] = fmt.Sprintf("answer active=%t held=%t not_held_until=%d", item.Answer.Active, item.Answer.Held, item.Answer.NotHeldUntil)
			case item.Error != nil:
				described[i] = fmt.Sprintf("error %d %s", item.Error.Status, item.Error.Code)
			}
		}
		first, again := answerAt(0), answerAt(3)
		same := first != nil && again != nil && reflect.DeepEqual(*first, *again)
		adaServed := live(0) && first.Session == w.adaSession && !first.Held && first.NotHeldUntil > time.Now().Unix()
		w.rep.check("tokens.batch.mixed",
			err == nil && got.status == http.StatusOK && one && !echoed && adaServed && same &&
				inactive(1) && inactive(2) && leeServed && scalarServed && service != nil && service.Active && service.Person == "" && service.Service != "",
			expected, fmt.Sprintf("HTTP %d, %d items for %d positions: [%s]; a token echoed: %t %s; lee's token on the scalar route: %s %s%s",
				got.status, len(items), len(positions), strings.Join(described, "; "), echoed, errText(err), scalar, errText(scalarErr), verdict),
			map[string]any{"items": described, "lee_scalar": scalar})
		w.rep.check("tokens.batch.duplicates", err == nil && got.status == http.StatusOK && adaServed && same && errorAt(0) == nil && errorAt(3) == nil,
			"a token named twice is answered at each of its positions with the same answer: ada's live answer, not held, with a not_held_until still ahead",
			fmt.Sprintf("positions 0 and 3 name ada's token; ada's answer live, not held, with a not_held_until still ahead: %t; the same answer at both: %t", adaServed, same), nil)
	}

	oversize := make([]string, oauthwire.MaxIntrospectionBatchTokens+1)
	for i := range oversize {
		oversize[i] = "x" + strconv.Itoa(i)
	}
	got, _, err := b.batch(ctx, oversize, w.apiToken)
	w.rep.check("tokens.batch.oversize", err == nil && got.status == http.StatusBadRequest && got.fields()["results"] == nil,
		"a batch of 50,001 tokens is refused whole, 400",
		fmt.Sprintf("50,001 tokens answered %d %s %s", got.status, got.code(), errText(err)), nil)
}

// setConnections lets the candidate's database take connections or not, ending each it holds when
// it takes none, through the server's own role: the failure of the batch's shared query.
func (w *tokensWorld) setConnections(ctx context.Context, allow bool) error {
	conn, err := pgx.Connect(ctx, w.o.adminURL)
	if err != nil {
		return fmt.Errorf("connect as the server's role: %w", err)
	}
	defer conn.Close(ctx)
	name := pgx.Identifier{w.o.databaseName}.Sanitize()
	if _, err := conn.Exec(ctx, "alter database "+name+" with allow_connections "+strconv.FormatBool(allow)); err != nil {
		return fmt.Errorf("alter the database's connections: %w", err)
	}
	if !allow {
		if _, err := conn.Exec(ctx, "select pg_terminate_backend(pid) from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()", w.o.databaseName); err != nil {
			return fmt.Errorf("end the database's connections: %w", err)
		}
	}
	return nil
}

func (w *tokensWorld) wholeQueryRow(ctx context.Context) {
	expected := "with the database taking no connections, a batch is refused whole, 503 DATABASE_UNAVAILABLE with no partial result, and answers again once it takes them"
	token, err := w.adaToken(ctx)
	var during answer
	if err == nil && w.o.adminURL != "" && w.o.databaseName != "" {
		if err = w.setConnections(ctx, false); err == nil {
			during, _, err = w.candidate.batch(ctx, []string{token}, w.apiToken)
		}
		if restore := w.setConnections(context.WithoutCancel(ctx), true); restore != nil && err == nil {
			err = restore
		}
	} else if err == nil {
		err = fmt.Errorf("the script passed no REVOCATION_PROBE_ADMIN_DATABASE_URL or REVOCATION_PROBE_DATABASE")
	}
	recovered := err == nil && until(ctx, 30*time.Second, 500*time.Millisecond, func() bool {
		got, _, batchErr := w.candidate.batch(ctx, []string{token}, w.apiToken)
		return batchErr == nil && got.status == http.StatusOK
	})
	w.rep.check("tokens.batch.whole-query-failure",
		err == nil && during.status == http.StatusServiceUnavailable && during.code() == "DATABASE_UNAVAILABLE" && during.fields()["results"] == nil && recovered,
		expected, fmt.Sprintf("the batch answered %d %s with results %t while the database took no connections; it answered 200 again after: %t %s",
			during.status, during.code(), during.fields()["results"] != nil, recovered, errText(err)), nil)
}

// --- Words ---------------------------------------------------------------------------------------

// firstLine is text's first line, trimmed.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// errText is err's words, "ok" for none.
func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

// shortCommit is a commit's first 12 hex digits.
func shortCommit(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	if commit == "" {
		return "(no commit)"
	}
	return commit
}

// sortStrings is texts sorted, in place.
func sortStrings(texts []string) []string {
	slices.Sort(texts)
	return texts
}
