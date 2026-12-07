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
	dispatch   *dispatchStand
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
	// The candidate asks the Dispatch stand-in about holds, and serves a not-held answer only with
	// a deadline, as an IAP deployment's broker does: the stand puts one on every answer but the
	// one person it is told to answer without, whom the gate then holds uncheckable.
	candidateSettings := append(append([]string{}, shared...),
		"BROKER_PROJECT_ACCESS_URL="+dispatch.url,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+dispatchTokenFile,
		"BROKER_HOLD_REQUIRES_DEADLINE=true",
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
		o: o, rep: rep, iss: iss, dispatch: dispatch,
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
	// lee's token is exchanged while Dispatch still answers lee with a deadline, and from then on
	// Dispatch answers lee not held with no deadline: the batch's uncheckable hold, read once the
	// gate's cache of the earlier answer (projectaccess.CacheTTL, 30 s) has lapsed.
	leeToken, err := w.candidate.exchange(ctx, key, exchangeForm(iss.mint(leePodAccount, exchangeAudience, w.leeUID), w.leeSession), "")
	if err != nil {
		return fmt.Errorf("lee's exchange: %w", err)
	}
	dispatch.setNoDeadline(lee)
	leeUndeadlinedFrom := time.Now()

	staged, stagedAt := w.stageKey(ctx)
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
	pause(ctx, time.Until(leeUndeadlinedFrom.Add(31*time.Second)))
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
	took := last.decided.Sub(revokeSent)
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
	w.rep.check(id, errRevoke == nil && inFlight.active && found && took <= revocationBound && keptInFlight && len(late) == 0 && keptLater, expected,
		fmt.Sprintf("each answer delayed %s, the broker's clock 1 s ahead, valid_for %s: the revoked token was last admitted %.3f s after the revocation was sent (the revocation answered after %.3f s: %s); the answer in flight across the commit admitted after it: %t; admissions past their answer's send plus valid_for: %d; the kept token admitted 12 s after: %t",
			delay, validFor, took.Seconds(), revokeAnswered.Sub(revokeSent).Seconds(), errText(errRevoke), keptInFlight, len(late), keptLater),
		map[string]any{"delay_seconds": delay.Seconds(), "last_admission_seconds": seconds(took), "late_admissions": len(late),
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

// exhaustedRow delays the one introspection of a cold token past its valid_for: the request that
// opened the flight and every waiter are refused as the broker unreachable, and none is admitted.
func (w *tokensWorld) exhaustedRow(ctx context.Context) {
	const waiters = 4
	expected := "an answer that arrives after its send plus valid_for admits neither the request that opened its flight nor any waiter: each is refused as the broker unreachable"
	token, err := w.adaToken(ctx)
	transport := newHolderTransport()
	var errs []error
	if err == nil {
		transport.track(token)
		transport.setDelay(9 * time.Second)
		_, errs, err = w.burst(ctx, transport, 15*time.Second, token, waiters)
	}
	unreachable := 0
	for _, e := range errs {
		if e != nil && errUnreachable(e) {
			unreachable++
		}
	}
	flights := transport.flightsOf(token)
	live := len(flights) == 1 && flights[0].active
	w.rep.check("tokens.validity.exhausted", err == nil && live && unreachable == waiters, expected,
		fmt.Sprintf("a live answer delayed 9 s (%d introspection, live %t): %d of %d requests refused as the broker unreachable %s", len(flights), live, unreachable, waiters, errText(err)),
		map[string]any{"refused_unreachable": unreachable})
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

// introspectionBurst is spec R2's burst of the introspection bucket of one source address, 22,400
// requests. It is written here, not read from the code under test (api.DefaultIntrospectionLimit),
// so a broker whose limit changed fails tokens.bucket.drained.
const introspectionBurst = 22400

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

// bucketRows drains the introspection bucket of drainAddress, and goes on draining it while the
// approval and sign-in controls are sent from the same address, so the bucket is still dry when
// each control arrives: the drain's answers that came while the controls were in flight are
// counted, and the controls' rows require one of them to be 429.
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
				mu.Unlock()
				got, err := b.postForm(drainCtx, ciphertoken.IntrospectPath, url.Values{"token": {"drain-" + strconv.Itoa(n)}}, w.apiToken, from)
				refused := err == nil && got.status == http.StatusTooManyRequests
				mu.Lock()
				switch {
				case err != nil:
					failures++
				case refused && (first429 == 0 || n < first429):
					first429 = n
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
	drainSent, drainFirst429, drainFailures := sent, first429, failures
	mu.Unlock()
	w.rep.check("tokens.bucket.drained", drainFirst429 >= floor,
		fmt.Sprintf("introspections from one source address run their own bucket dry (429) only past spec R2's burst of %d: the first 429 answers request %d or later (the burst less the %d concurrent senders)", introspectionBurst, floor, drainWorkers),
		fmt.Sprintf("%d introspections from %s in %.1f s, until the controls had been answered; the first 429 answered request %d, %.1f s in; %d failed to send", drainSent, drainAddress, time.Since(started).Seconds(), drainFirst429, drained.Seconds(), drainFailures),
		map[string]any{"sent": drainSent, "first_429": drainFirst429, "burst": introspectionBurst, "floor": floor})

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
	expected := "one 200 with one item per position in order: ada's live answer, the revoked token's and the unknown string's inactive answers, ada's answer again at the duplicate, 503 HOLD_UNCHECKABLE at lee's (Dispatch answers lee not held with no deadline, which this broker requires: BROKER_HOLD_REQUIRES_DEADLINE) and the job's live answer, each item one of answer or error, and no token echoed; the scalar route answers lee's token 503 HOLD_UNCHECKABLE too"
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
		hold := errorAt(4)
		uncheckable := hold != nil && hold.Status == http.StatusServiceUnavailable && hold.Code == "HOLD_UNCHECKABLE"
		// The scalar route's answer for lee's token on the same stack: the hold path both routes
		// share (oauth.HoldAnswer) must give it the same 503, so a batch that admits lee while
		// the scalar route refuses lee is the batch path's defect, and a scalar that admits lee
		// too is a stack that put lee behind no hold check.
		scalarStatus, scalarAnswer, scalarGot, scalarErr := b.introspect(ctx, leeToken, w.apiToken)
		scalar := fmt.Sprintf("%d %s", scalarStatus, scalarGot.code())
		if scalarStatus == http.StatusOK {
			scalar = fmt.Sprintf("200 active=%t not_held_until=%d", scalarAnswer.Active, scalarAnswer.NotHeldUntil)
		}
		scalarUncheckable := scalarErr == nil && scalarStatus == http.StatusServiceUnavailable && scalarGot.code() == "HOLD_UNCHECKABLE"
		verdict := ""
		switch {
		case scalarUncheckable && !uncheckable:
			verdict = "; the scalar route refuses lee HOLD_UNCHECKABLE and the batch does not: the batch path's defect"
		case !scalarUncheckable && !uncheckable:
			verdict = "; neither route refuses lee HOLD_UNCHECKABLE: the stack put lee behind no uncheckable hold"
		}
		service := answerAt(5)
		described := make([]string, len(items))
		for i, item := range items {
			switch {
			case item.Answer != nil:
				described[i] = fmt.Sprintf("answer active=%t not_held_until=%d", item.Answer.Active, item.Answer.NotHeldUntil)
			case item.Error != nil:
				described[i] = fmt.Sprintf("error %d %s", item.Error.Status, item.Error.Code)
			}
		}
		w.rep.check("tokens.batch.mixed",
			err == nil && got.status == http.StatusOK && one && !echoed && live(0) && answerAt(0).Session == w.adaSession &&
				inactive(1) && inactive(2) && uncheckable && scalarUncheckable && service != nil && service.Active && service.Person == "" && service.Service != "",
			expected, fmt.Sprintf("HTTP %d, %d items for %d positions: [%s]; a token echoed: %t %s; lee's token on the scalar route: %s %s%s",
				got.status, len(items), len(positions), strings.Join(described, "; "), echoed, errText(err), scalar, errText(scalarErr), verdict),
			map[string]any{"items": described, "lee_scalar": scalar})
		first, again := answerAt(0), answerAt(3)
		same := first != nil && again != nil && again.Active && again.Session == first.Session && again.Person == first.Person && again.ExpiresAt == first.ExpiresAt
		w.rep.check("tokens.batch.duplicates", same,
			"a token named twice is answered at each of its positions, the same answer",
			fmt.Sprintf("positions 0 and 3 name one token; the same answer at both: %t", same), nil)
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
