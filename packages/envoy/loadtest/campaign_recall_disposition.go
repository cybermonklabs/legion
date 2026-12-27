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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const recallDispositionBoundary = "The existing authorized worker attests that it read the exact root last-use and public Dispatch record versions, verified existing reader and disposition authorization, and excluded future mounts. This command checks identities, record inventory and Kubernetes preconditions; it does not authenticate the root, authorize the worker, or independently verify Dispatch publication."

type recallDispositionReference struct {
	URI           string `json:"uri"`
	Version       int64  `json:"version,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
}

type recallDispositionIdentity struct {
	Campaign        string            `json:"campaign"`
	Attempt         string            `json:"attempt"`
	Namespace       string            `json:"namespace"`
	Claim           string            `json:"claim"`
	UID             string            `json:"uid"`
	ResourceVersion string            `json:"resource_version"`
	ContentVersion  string            `json:"content_version"`
	FileVersion     string            `json:"file_version"`
	BinarySHA256    string            `json:"binary_sha256"`
	HeadCommit      string            `json:"head_commit"`
	MainCommit      string            `json:"main_commit"`
	SourceFiles     map[string]string `json:"source_files"`
}

type recallDispositionPublicRecord struct {
	Kind   string                     `json:"kind"`
	Name   string                     `json:"name"`
	SHA256 string                     `json:"sha256"`
	Bytes  int64                      `json:"bytes"`
	Record recallDispositionReference `json:"record"`
}

type recallDispositionAttestation struct {
	Schema                       string                          `json:"schema"`
	Identity                     recallDispositionIdentity       `json:"identity"`
	RootIssue                    string                          `json:"root_issue"`
	RootLastUse                  recallDispositionReference      `json:"root_last_use"`
	LastUse                      string                          `json:"last_use"`
	Consumers                    map[string]bool                 `json:"consumers"`
	StoppedBeforeLastUse         bool                            `json:"stopped_before_last_use"`
	WorkerVerifiedAuthorization  bool                            `json:"worker_verified_authorization"`
	WorkerReadRootRecord         bool                            `json:"worker_read_root_record"`
	WorkerVerifiedPublicRecords  bool                            `json:"worker_verified_public_records"`
	WorkerVerifiedNoFutureMounts bool                            `json:"worker_verified_no_future_mounts"`
	ArtifactInventory            map[string]string               `json:"artifact_inventory"`
	PublicRecords                []recallDispositionPublicRecord `json:"public_records"`
}

type recallDispositionTerminal struct {
	Schema          string `json:"schema"`
	Attempt         string `json:"attempt"`
	Claim           string `json:"claim"`
	Job             string `json:"job"`
	Container       string `json:"container"`
	JobUID          string `json:"job_uid"`
	Pod             string `json:"pod"`
	PodUID          string `json:"pod_uid"`
	Condition       string `json:"condition"`
	JobReason       string `json:"job_reason"`
	ContainerReason string `json:"container_reason"`
	ExitStatus      *int   `json:"exit_status"`
	StartedAt       string `json:"started_at"`
	EndedAt         string `json:"ended_at"`
	Logs            string `json:"logs"`
}

type recallDispositionPublication struct {
	Schema               string                     `json:"schema"`
	ReceiptSHA256        string                     `json:"receipt_sha256"`
	Record               recallDispositionReference `json:"record"`
	WorkerVerifiedRecord bool                       `json:"worker_verified_record"`
}

type recallDispositionReceipt struct {
	Schema               string                          `json:"schema"`
	Identity             recallDispositionIdentity       `json:"identity"`
	RootLastUse          recallDispositionReference      `json:"root_last_use"`
	RootIssue            string                          `json:"root_issue"`
	PublicRecords        []recallDispositionPublicRecord `json:"public_records"`
	Terminal             recallDispositionTerminal       `json:"terminal"`
	Files                []recallCollectedFile           `json:"files"`
	ArtifactInventory    map[string]string               `json:"artifact_inventory"`
	RequestedAt          time.Time                       `json:"requested_at"`
	ConfirmedAt          time.Time                       `json:"confirmed_at"`
	Confirmation         string                          `json:"confirmation"`
	VerificationBoundary string                          `json:"verification_boundary"`
	StorageReclaim       string                          `json:"storage_reclaim"`
}

type recallDispositionJournal struct {
	Schema       string                        `json:"schema"`
	InputSHA256  string                        `json:"input_sha256"`
	Phase        string                        `json:"phase"`
	Attestation  recallDispositionAttestation  `json:"attestation"`
	Terminal     recallDispositionTerminal     `json:"terminal"`
	Files        []recallCollectedFile         `json:"files"`
	RequestedAt  time.Time                     `json:"requested_at"`
	ConfirmedAt  time.Time                     `json:"confirmed_at"`
	Confirmation string                        `json:"confirmation"`
	Publication  *recallDispositionPublication `json:"publication,omitempty"`
}

type recallDispositionClaim struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		UID               string            `json:"uid"`
		ResourceVersion   string            `json:"resourceVersion"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
		OwnerReferences   []json.RawMessage `json:"ownerReferences"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
	} `json:"metadata"`
}

var (
	recallDispositionIssue     = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)
	recallDispositionRootRef   = regexp.MustCompile(`^dispatch://[A-Z][A-Z0-9]*-[1-9][0-9]*/(ask|comment)/[A-Za-z0-9_.-]{1,253}$`)
	recallDispositionPublicRef = regexp.MustCompile(`^dispatch://[A-Z][A-Z0-9]*-[1-9][0-9]*/artifact/[A-Za-z0-9_.-]{1,253}$`)
	recallDispositionToken     = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,253}$`)
	recallDispositionCommit    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	recallDispositionRevision  = regexp.MustCompile(`^[1-9][0-9]{0,30}$`)
)

var recallDispositionArtifacts = []string{
	"source/meaning-recall-check.md", "source/meaning-recall-check.sh",
	"source/api__meaning_recall_check_test.go", "source/meaning_recall_contract_test.go.txt",
	"executable/meaning-recall.test", "executable/recall-head.txt", "executable/recall-main.txt",
	"executable/recall-version.txt", "executable/recall-binary.sha256",
	"outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended",
	"outcome/ready.log", "outcome/signal", "outcome/free_bytes", "output/evidence.jsonl", "outcome/monitor.json",
}

func runRecallDispose(args []string) error {
	fs := newCommandFlagSet("recall-dispose", "-state <campaign dir> -attestation <json> -operator-state <persistent dir> [-publication <json>]",
		`Disposes of exactly one retained recall attempt claim after recorded last use across testing,
review, diagnosis, comparison, collection retry and acceptance, including failed attempts.
Producer acceptance alone, unresolved last use and work stopped before last use are refused.
This is an explicit operator command, never campaign cleanup or a calendar expiry.

`+recallDispositionBoundary+`

Before invoking this command, the worker must read the referenced root record and every exact
public record version through its existing Dispatch access. Publish the original four public
source files, identities, complete non-private outcome and collection receipts and content digests
outside the claim first. Private rows, raw stdout/stderr and executable bytes are not inputs.
A JSON assertion is not proof that these records exist or that this worker is authorized.
root_issue must be the campaign's -recall-root-issue, other than its -issue. Before any deletion
intent, and again before a resume sends the delete, the command reads Dispatch through 'dispatch
api': the top of -issue's tree (its project's highest issue with the legion label, in any letter
case, on its chain of parents) must be root_issue, and root_last_use must name a comment on it that
is not deleted, or an ask on it that a person answered (state answered, with its answer); an open,
resolved or unknown ask refuses. Any failed or unexpected read refuses. A resume after the delete
was sent confirms and publishes without reading Dispatch. root_last_use binds its exact ask/comment URI
and content_sha256 read back by the worker; it takes no artifact version. Public artifacts take
their actual positive versions. artifact_inventory records explicit presence/absence of the
retained files and must match the collected outcome/artifacts manifest and file hashes.

The command compares campaign state, outcome and collection identities with a fresh exact claim
read, refuses pods or Jobs referencing it, and submits DeleteOptions with both UID and
resourceVersion preconditions through the existing kubectl API transport. It removes no users,
creates no credentials and never deletes a same-name replacement. Claim absence does not prove
physical disk erasure; the existing storage class controls reclamation.

Where -state was restored from the campaign's records (loadgen campaign-records -out the campaign's
own state path), the attempt's private files, which no record holds, are collected again from its own
claim through the read-only collector, once Dispatch names the root and the claim holds the attested
UID and resourceVersion; each must match the collection receipt's size and SHA-256.

Preserve -operator-state on the existing worker's persistent storage through deletion and receipt
publication; disposable issue-pod staging is not sufficient. It journals intent before deletion
and confirmation before writing receipt.json. Resume with the same three inputs after an error.
An accepted deletion still visible in Kubernetes is pending: remove no finalizers or users to
force it. A changed original revision is refused, not automatically reauthorized.

After confirmed deletion, exit 5 means receipt publication is pending, not durable publication.
Use the existing route: dispatch artifact --issue <issue> --name <unique-receipt>.json --path
<operator-state>/receipt.json. Read back its exact version, verify its bytes and SHA-256, then
supply -publication with schema recall-disposition-publication-v1, receipt_sha256, record
{uri,version}, and worker_verified_record:true. Publication failure leaves the receipt recoverable;
resume never deletes a replacement. Exit 0 records the worker's verified publication attestation.
This source command neither removes the prepared-execution custody refusal nor authorizes a real
recall, a real deletion, a new reader, a grant or a private-evidence upload.`)
	state := fs.String("state", "", "existing campaign state directory (required)")
	input := fs.String("attestation", "", "strict recall-disposition-attestation-v1 JSON; see cloudsql-shapes.md (required)")
	operator := fs.String("operator-state", "", "one persistent operator directory per claim UID; keep through publication (required)")
	publication := fs.String("publication", "", "worker's exact-version receipt publication attestation; resume only")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *state == "" || *input == "" || *operator == "" {
		return errors.New("-state, -attestation and -operator-state are required; no positional arguments are accepted")
	}
	var att recallDispositionAttestation
	if _, err := readRecallDispositionJSON(*input, &att); err != nil {
		return errors.New("cannot read a strict disposition attestation; supply only the documented non-private fields")
	}
	if err := att.validate(); err != nil {
		return err
	}
	return recallDispose(context.Background(), *state, *operator, *publication, att)
}

func readRecallDispositionJSON(path string, value any) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("disposition JSON exceeds the 1 MiB input limit or cannot be read")
	}
	if err := decodeRecallDispositionJSON(data, value); err != nil {
		return nil, err
	}
	return data, nil
}

func decodeRecallDispositionJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return errors.New("invalid disposition JSON fields")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("disposition JSON must contain exactly one value")
	}
	return nil
}

func recallDispositionSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (a recallDispositionAttestation) validate() error {
	if a.Schema != "recall-disposition-attestation-v1" || a.LastUse != "recorded-all-consumers" || a.StoppedBeforeLastUse {
		return errors.New("recorded all-consumer last use is required; stopped work requires a preservation-or-destruction decision through the root")
	}
	if !a.WorkerVerifiedAuthorization || !a.WorkerReadRootRecord || !a.WorkerVerifiedPublicRecords || !a.WorkerVerifiedNoFutureMounts {
		return errors.New("the existing authorized worker must verify authorization, exact root/public records and exclusion of future mounts before disposition")
	}
	if !recallDispositionIssue.MatchString(a.RootIssue) || !recallDispositionRootRef.MatchString(a.RootLastUse.URI) || !strings.HasPrefix(a.RootLastUse.URI, "dispatch://"+a.RootIssue+"/") || a.RootLastUse.Version != 0 || !recallArtifactHash.MatchString(a.RootLastUse.ContentSHA256) {
		return errors.New("the root last-use record requires the configured root issue's exact ask/comment reference and read-back content SHA-256, not an invented artifact version")
	}
	if len(a.Consumers) != 6 {
		return errors.New("last use must cover exactly the six documented consumer uses")
	}
	for _, consumer := range []string{"testing", "review", "diagnosis", "comparison", "collection_retry", "acceptance"} {
		if !a.Consumers[consumer] {
			return errors.New("another consumer may still need the retained claim; producer acceptance alone is insufficient")
		}
	}
	if len(a.ArtifactInventory) != len(recallDispositionArtifacts) {
		return errors.New("the complete retained-artifact presence/absence inventory is required")
	}
	for _, name := range recallDispositionArtifacts {
		if status := a.ArtifactInventory[name]; status != "present" && status != "absent" {
			return errors.New("every retained artifact must have an explicit present or absent status")
		}
	}
	i := a.Identity
	for _, name := range []string{i.Campaign, i.Attempt, i.Namespace, i.Claim} {
		if !recallKubeName.MatchString(name) {
			return errors.New("campaign, attempt, namespace and claim must be exact Kubernetes names")
		}
	}
	if !recallDispositionToken.MatchString(i.UID) || !recallDispositionRevision.MatchString(i.ResourceVersion) || !recallDispositionCommit.MatchString(i.HeadCommit) || !recallDispositionCommit.MatchString(i.MainCommit) {
		return errors.New("an exact claim UID/resourceVersion and full head/main commits are required")
	}
	if !recallArtifactHash.MatchString(i.ContentVersion) || !recallArtifactHash.MatchString(i.FileVersion) || !recallArtifactHash.MatchString(i.BinarySHA256) || len(i.SourceFiles) != len(campaignPreparedFiles) {
		return errors.New("complete content, filename-map, executable and four-source identities are required")
	}
	for _, name := range campaignPreparedFiles {
		if !recallArtifactHash.MatchString(i.SourceFiles[name]) {
			return errors.New("the four original source names and hashes are required; private rows are not accepted")
		}
	}
	if recallVersionHash(i.SourceFiles) != i.FileVersion {
		return errors.New("the filename-map version differs from the original source identities")
	}
	if len(a.PublicRecords) != len(campaignPreparedFiles)+4 {
		return errors.New("the durable public inventory requires four source records plus identities, outcome, collection and digests")
	}
	seen := map[string]bool{}
	for _, record := range a.PublicRecords {
		key := record.Kind + "/" + record.Name
		if seen[key] || !recallDispositionPublicRef.MatchString(record.Record.URI) || record.Record.Version <= 0 || record.Record.ContentSHA256 != "" || !recallArtifactHash.MatchString(record.SHA256) || record.Bytes < 0 {
			return errors.New("public inventory has an invalid, duplicate or unversioned record")
		}
		seen[key] = true
		if record.Kind == "source" {
			if i.SourceFiles[record.Name] != record.SHA256 {
				return errors.New("a public source record differs from the attempt's source identity")
			}
		} else if (record.Kind != "identities" && record.Kind != "outcome" && record.Kind != "collection" && record.Kind != "digests") || record.Name != record.Kind {
			return errors.New("public records accept only the documented identities, hashes, counts and exact references")
		}
	}
	for _, name := range campaignPreparedFiles {
		if !seen["source/"+name] {
			return errors.New("a required durable public source record is missing")
		}
	}
	for _, kind := range []string{"identities", "outcome", "collection", "digests"} {
		if !seen[kind+"/"+kind] {
			return errors.New("a required durable public identity, outcome, collection or digest record is missing")
		}
	}
	return nil
}

func (t recallDispositionTerminal) validate(i recallDispositionIdentity) error {
	if t.Schema != "recall-terminal-v1" || t.Attempt != i.Attempt || t.Claim != i.Claim || t.Job != i.Attempt+"-recall" || t.Container != "recall" || (t.Condition != "Complete" && t.Condition != "Failed" && t.Condition != "Lost") || (t.Logs != "ok" && t.Logs != "failed") {
		return errors.New("the retained terminal receipt is missing, incomplete or belongs to another attempt")
	}
	if t.ExitStatus != nil && (*t.ExitStatus < 0 || *t.ExitStatus > 255) {
		return errors.New("the terminal exit receipt is invalid")
	}
	for _, token := range []string{t.JobUID, t.Pod, t.PodUID, t.JobReason, t.ContainerReason} {
		if token != "" && !recallDispositionToken.MatchString(token) {
			return errors.New("the terminal identity contains non-public fields")
		}
	}
	var start, end time.Time
	var err error
	if t.StartedAt != "" {
		start, err = time.Parse(time.RFC3339, t.StartedAt)
		if err != nil {
			return errors.New("the terminal start time is invalid")
		}
	}
	if t.EndedAt != "" {
		end, err = time.Parse(time.RFC3339, t.EndedAt)
		if err != nil || (!start.IsZero() && end.Before(start)) {
			return errors.New("the terminal end time is invalid")
		}
	}
	return nil
}

const recallDispositionTreeDepth = 32

const recallDispositionBound = 2 * time.Minute

type recallDispositionIssueRecord struct {
	Key     string   `json:"key"`
	Parent  *string  `json:"parent"`
	Labels  []string `json:"labels"`
	Project string   `json:"project"`
}

type recallDispositionRootRecord struct {
	ID        string    `json:"id"`
	IssueKey  string    `json:"issue_key"`
	DeletedAt *string   `json:"deleted_at"`
	State     string    `json:"state"`
	Answer    *struct{} `json:"answer"`
}

func recallDispositionDispatchRead(ctx context.Context, path string, value any) error {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "dispatch", "api", "--path", path)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("no answer from Dispatch to GET %s", path)
	}
	if err := json.Unmarshal(out.Bytes(), value); err != nil {
		return fmt.Errorf("the answer from Dispatch to GET %s is not the expected JSON", path)
	}
	return nil
}

func recallDispositionTreeTop(ctx context.Context, own string) (string, error) {
	seen := map[string]bool{}
	key, project, top := own, "", ""
	for !seen[key] && len(seen) < recallDispositionTreeDepth {
		seen[key] = true
		var issue recallDispositionIssueRecord
		if err := recallDispositionDispatchRead(ctx, "/api/v1/issues/"+key, &issue); err != nil {
			return "", err
		}
		if issue.Key != key || issue.Project == "" {
			return "", fmt.Errorf("the answer for %s names issue %q of project %q", key, issue.Key, issue.Project)
		}
		if project == "" {
			project = issue.Project
		}
		if issue.Project != project {
			return top, nil
		}
		if slices.ContainsFunc(issue.Labels, func(label string) bool { return strings.EqualFold(label, "legion") }) {
			top = key
		}
		if issue.Parent == nil {
			return top, nil
		}
		if !recallDispositionIssue.MatchString(*issue.Parent) {
			return "", fmt.Errorf("the answer for %s names %q its parent", key, *issue.Parent)
		}
		key = *issue.Parent
	}
	return "", fmt.Errorf("the parents of %s repeat or run deeper than %d issues", own, recallDispositionTreeDepth)
}

func recallDispositionRoot(ctx context.Context, state string, a recallDispositionAttestation) error {
	st, err := readCampaignState(state)
	if err != nil {
		return errors.New("the existing campaign state cannot be read")
	}
	own := st.Config.Issue
	if !recallDispositionIssue.MatchString(own) {
		return errors.New("the campaign recorded no own issue (-issue), so its tree's root cannot be read from Dispatch; preserve the volume")
	}
	root := st.Config.RecallRootIssue
	if root != a.RootIssue {
		return errors.New("the attestation's root issue is not the root issue the campaign recorded at its start (-recall-root-issue); only that root's recorded last use permits disposal")
	}
	if root == own {
		return errors.New("the recorded root issue is the campaign's own issue; only the top of its tree records last use")
	}
	top, err := recallDispositionTreeTop(ctx, own)
	if err != nil {
		return fmt.Errorf("the top of %s's tree cannot be read from Dispatch (%v); preserve the volume", own, err)
	}
	if top != root {
		return fmt.Errorf("the top of %s's tree in Dispatch, its project's highest issue with the legion label, is %q, not the recorded root %s; preserve the volume", own, top, root)
	}
	parts := strings.Split(strings.TrimPrefix(a.RootLastUse.URI, "dispatch://"), "/")
	answer := map[string]json.RawMessage{}
	if err := recallDispositionDispatchRead(ctx, "/api/v1/"+parts[1]+"s/"+parts[2], &answer); err != nil {
		return fmt.Errorf("the root's last-use record cannot be read from Dispatch (%v); preserve the volume", err)
	}
	var record recallDispositionRootRecord
	if err := json.Unmarshal(answer[parts[1]], &record); err != nil || record.ID != parts[2] || record.IssueKey != root || record.DeletedAt != nil || (parts[1] == "ask" && (record.State != "answered" || record.Answer == nil)) {
		return fmt.Errorf("the root's last-use record %s %s is not a live comment or an answered ask on %s in Dispatch; preserve the volume", parts[1], parts[2], root)
	}
	return nil
}

func recallDispositionInputs(state string, a recallDispositionAttestation) (recallDispositionTerminal, []recallCollectedFile, error) {
	var terminal recallDispositionTerminal
	st, err := readCampaignState(state)
	if err != nil {
		return terminal, nil, errors.New("the existing campaign state cannot be read")
	}
	i := a.Identity
	if st.ID != i.Campaign || st.Config.Namespace != i.Namespace || !st.Config.RecallLauncher {
		return terminal, nil, errors.New("the campaign or namespace does not match this retained prepared attempt")
	}
	var job *campaignJob
	for _, candidate := range st.Jobs {
		if candidate != nil && candidate.Name == i.Attempt {
			if job != nil {
				return terminal, nil, errors.New("the attempt is ambiguous in campaign state")
			}
			job = candidate
		}
	}
	if job == nil || job.Role != campaignRoleRecall {
		return terminal, nil, errors.New("the exact recall attempt is absent from campaign state")
	}
	if namespace := argAfterFlag(job.Args, "--namespace"); namespace != "" && namespace != i.Namespace {
		return terminal, nil, errors.New("the state-recorded attempt namespace differs")
	}
	for flag, want := range map[string]string{"--check-claim": i.Claim, "--check-version": i.ContentVersion, "--check-file-version": i.FileVersion, "--check-binary-sha": i.BinarySHA256, "--check-commit": i.HeadCommit} {
		if argAfterFlag(job.Args, flag) != want {
			return terminal, nil, errors.New("the state-recorded attempt arguments differ from the disposition identities")
		}
	}
	env := map[string]string{}
	for n := 0; n+1 < len(job.Args); n++ {
		if job.Args[n] == "--check-env" {
			name, value, ok := strings.Cut(job.Args[n+1], "=")
			if !ok || env[name] != "" {
				return terminal, nil, errors.New("the state-recorded recall environment is ambiguous")
			}
			env[name] = value
		}
	}
	if env["CB_RECALL_HEAD_SHA"] != i.HeadCommit || env["CB_RECALL_MAIN_SHA"] != i.MainCommit {
		return terminal, nil, errors.New("the state-recorded head/main identities differ")
	}
	matchedVersion := false
	for _, version := range st.RecallVersions {
		if version != nil && version.Hash == i.FileVersion && version.ContentVersion == i.ContentVersion && maps.Equal(version.Files, i.SourceFiles) {
			matchedVersion = true
		}
	}
	if !matchedVersion {
		return terminal, nil, errors.New("the campaign's original source version does not match")
	}
	outcomeBytes, err := os.ReadFile(filepath.Join(job.Dir, campaignRecallFile))
	if err != nil {
		return terminal, nil, errors.New("the complete non-private outcome receipt is required before deletion")
	}
	var outcome struct {
		Claim             string                    `json:"claim"`
		ContentVersion    string                    `json:"content_version"`
		FileVersion       string                    `json:"file_version"`
		BinarySHA256      string                    `json:"binary_sha256"`
		Terminal          recallDispositionTerminal `json:"terminal"`
		CollectionPending *bool                     `json:"collection_pending"`
	}
	if json.Unmarshal(outcomeBytes, &outcome) != nil || outcome.Claim != i.Claim || outcome.ContentVersion != i.ContentVersion || outcome.FileVersion != i.FileVersion || outcome.BinarySHA256 != i.BinarySHA256 || outcome.CollectionPending == nil || *outcome.CollectionPending {
		return terminal, nil, errors.New("the actual outcome is uncollected or its identities differ")
	}
	terminal = outcome.Terminal
	if err := terminal.validate(i); err != nil {
		return terminal, nil, err
	}
	var collection campaignRecallReceipt
	collectionBytes, err := readRecallDispositionJSON(filepath.Join(job.Dir, "recall-evidence.json"), &collection)
	if err != nil || collection.Claim != i.Claim || collection.CollectedAt.IsZero() || collection.Bytes < 0 || collection.Rows < 0 {
		return terminal, nil, errors.New("a complete collection receipt for the exact claim is required")
	}
	if (collection.ContentVersion != "" && collection.ContentVersion != i.ContentVersion) || (collection.FileVersion != "" && collection.FileVersion != i.FileVersion) || (collection.BinarySHA256 != "" && collection.BinarySHA256 != i.BinarySHA256) || (len(collection.SourceFiles) != 0 && !maps.Equal(collection.SourceFiles, i.SourceFiles)) {
		return terminal, nil, errors.New("the collection identities differ from the attempt")
	}
	seen := map[string]recallCollectedFile{}
	for _, file := range collection.Files {
		if !recallArtifactName.MatchString(file.Name) || file.Bytes < 0 || !recallArtifactHash.MatchString(file.SHA256) {
			return terminal, nil, errors.New("the collection inventory contains invalid names, counts or hashes")
		}
		if _, duplicate := seen[file.Name]; duplicate {
			return terminal, nil, errors.New("the collection inventory is ambiguous")
		}
		seen[file.Name] = file
		if strings.HasPrefix(file.Name, "source/") && i.SourceFiles[strings.TrimPrefix(file.Name, "source/")] != file.SHA256 {
			return terminal, nil, errors.New("a retained source digest differs from the original source")
		}
		if file.Name == "executable/meaning-recall.test" && file.SHA256 != i.BinarySHA256 {
			return terminal, nil, errors.New("the retained executable digest differs")
		}
	}
	if evidence, exists := seen["output/evidence.jsonl"]; collection.Absent == exists || (!collection.Absent && (evidence.Bytes != collection.Bytes || evidence.SHA256 != collection.SHA256)) || (collection.Absent && (collection.Bytes != 0 || collection.SHA256 != "" || collection.Rows != 0)) {
		return terminal, nil, errors.New("the collection's explicit evidence absence, size or digest is inconsistent")
	}
	if err := verifyRecallDispositionInventory(state, a, terminal, collection, seen); err != nil {
		return terminal, nil, err
	}
	identityBytes, _ := json.Marshal(i)
	digestBytes, _ := json.Marshal(struct {
		Files     []recallCollectedFile `json:"files"`
		Artifacts map[string]string     `json:"artifacts"`
	}{collection.Files, a.ArtifactInventory})
	payloads := map[string][]byte{"identities": identityBytes, "outcome": outcomeBytes, "collection": collectionBytes, "digests": digestBytes}
	for _, record := range a.PublicRecords {
		if record.Kind == "source" {
			if actual, exists := seen["source/"+record.Name]; exists && actual.Bytes != record.Bytes {
				return terminal, nil, errors.New("a durable public source size differs from the collection receipt")
			}
			continue
		}
		data := payloads[record.Kind]
		if record.SHA256 != recallDispositionSHA256(data) || record.Bytes != int64(len(data)) {
			return terminal, nil, errors.New("a durable public record's digest or size differs from the state-recorded identities and actual receipts")
		}
	}
	return terminal, collection.Files, nil
}

func recollectRecallDisposition(ctx context.Context, state string, i recallDispositionIdentity) (bool, error) {
	private := filepath.Join(state, "recall-private", i.Attempt)
	if _, err := os.Stat(private); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	st, err := readCampaignState(state)
	if err != nil {
		return false, errors.New("the existing campaign state cannot be read")
	}
	attempt := slices.IndexFunc(st.Jobs, func(j *campaignJob) bool { return j != nil && j.Name == i.Attempt })
	if attempt < 0 {
		return false, nil
	}
	receipt, err := recallEvidenceFromJob(st.Jobs[attempt].Dir)
	if err != nil || len(receipt.Files) == 0 {
		return false, nil
	}
	claim, err := readRecallDispositionClaim(ctx, i)
	if err != nil {
		return false, err
	}
	if claim == nil || claim.Metadata.UID != i.UID || claim.Metadata.ResourceVersion != i.ResourceVersion || claim.Metadata.DeletionTimestamp != "" {
		return false, errors.New("the original claim UID/resourceVersion is absent, changed or already deleting, so its retained files cannot be collected again")
	}
	if err := recallDispositionUnused(ctx, i); err != nil {
		return false, err
	}
	k := kubeCampaignCluster{cfg: st.Config, dir: state}
	staging := private + ".collecting"
	defer func() { _ = os.RemoveAll(staging) }()
	again, err := k.collectRecall(ctx, i.Claim, staging)
	_, goneErr := k.kubectl(ctx, "delete", "pod", i.Claim+"-collector", "--ignore-not-found", "--wait=true", "--timeout=60s")
	if err := errors.Join(err, goneErr); err != nil {
		return false, fmt.Errorf("collecting the attempt's retained files again from its own claim: %w", err)
	}
	byName := func(a, b recallCollectedFile) int { return strings.Compare(a.Name, b.Name) }
	if !slices.Equal(slices.SortedFunc(slices.Values(again.Files), byName), slices.SortedFunc(slices.Values(receipt.Files), byName)) {
		return false, errors.New("the claim's retained files differ from the attempt's collection receipt; preserve the volume")
	}
	return true, os.Rename(staging, private)
}

func verifyRecallDispositionInventory(state string, a recallDispositionAttestation, terminal recallDispositionTerminal, collection campaignRecallReceipt, files map[string]recallCollectedFile) error {
	for _, name := range recallDispositionArtifacts {
		_, present := files[name]
		if present != (a.ArtifactInventory[name] == "present") {
			return errors.New("the declared artifact presence/absence differs from the verified collection inventory")
		}
	}
	inventory, exists := files["outcome/artifacts"]
	if !exists {
		if len(files) == 0 && collection.Absent && terminal.Condition != "Complete" && terminal.StartedAt == "" && terminal.EndedAt == "" && terminal.ExitStatus == nil && terminal.PodUID == "" && terminal.Pod == "" {
			return nil
		}
		return errors.New("the retained presence/absence inventory must be collected before disposition")
	}
	data, err := os.ReadFile(filepath.Join(state, "recall-private", a.Identity.Attempt, "outcome", "artifacts"))
	if err != nil || len(data) > 8192 || int64(len(data)) != inventory.Bytes || recallDispositionSHA256(data) != inventory.SHA256 {
		return errors.New("the collected retained presence/absence inventory is missing or differs from its verified digest")
	}
	actual := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || (fields[0] != "present" && fields[0] != "absent") || actual[fields[1]] != "" {
			return errors.New("the retained artifact inventory is malformed")
		}
		actual[fields[1]] = fields[0]
	}
	if !maps.Equal(actual, a.ArtifactInventory) {
		return errors.New("the retained artifact inventory differs from the explicit disposition inventory")
	}
	known := map[string]bool{"outcome/artifacts": true}
	for _, name := range recallDispositionArtifacts {
		known[name] = true
	}
	for name := range files {
		if !known[name] {
			return errors.New("the collection includes an artifact outside the retained inventory")
		}
	}
	if terminal.Condition == "Complete" || !collection.Absent {
		for _, name := range recallDispositionArtifacts[:9] {
			if a.ArtifactInventory[name] != "present" {
				return errors.New("a completed or evidence-producing attempt is missing retained source or executable identities")
			}
		}
	}
	if terminal.Condition == "Complete" {
		for _, name := range []string{"outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended", "outcome/free_bytes"} {
			if a.ArtifactInventory[name] != "present" {
				return errors.New("a completed attempt is missing required retained actual-outcome artifacts")
			}
		}
	}
	return nil
}

func readRecallDispositionClaim(ctx context.Context, i recallDispositionIdentity) (*recallDispositionClaim, error) {
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: i.Namespace}}
	out, err := k.kubectl(ctx, "get", "pvc", i.Claim, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, errors.New("the exact retained claim could not be read; no deletion is confirmed")
	}
	if out == "" {
		return nil, nil
	}
	var claim recallDispositionClaim
	if json.Unmarshal([]byte(out), &claim) != nil || claim.APIVersion != "v1" || claim.Kind != "PersistentVolumeClaim" || claim.Metadata.Name != i.Claim || claim.Metadata.Namespace != i.Namespace || claim.Metadata.UID == "" || claim.Metadata.ResourceVersion == "" {
		return nil, errors.New("the exact claim read has uncertain identity")
	}
	return &claim, nil
}

func verifyRecallDispositionClaim(claim *recallDispositionClaim, i recallDispositionIdentity, terminal recallDispositionTerminal) error {
	if claim == nil || claim.Metadata.UID != i.UID || claim.Metadata.ResourceVersion != i.ResourceVersion || claim.Metadata.DeletionTimestamp != "" || len(claim.Metadata.OwnerReferences) != 0 {
		return errors.New("the original claim UID/resourceVersion is absent, changed, already deleting or owned; preserve it and resolve the exact attempt")
	}
	for key, want := range map[string]string{"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall-evidence", "dispatch-loadtest/run": i.Attempt, "dispatch-loadtest/recall-attempt": i.Attempt} {
		if claim.Metadata.Labels[key] != want {
			return errors.New("the retained claim labels do not identify this exact attempt")
		}
	}
	for key, want := range map[string]string{"dispatch-loadtest/content-version": i.ContentVersion, "dispatch-loadtest/file-version": i.FileVersion, "dispatch-loadtest/binary-sha256": i.BinarySHA256, "dispatch-loadtest/head-commit": i.HeadCommit, "dispatch-loadtest/main-commit": i.MainCommit} {
		if claim.Metadata.Annotations[key] != want {
			return errors.New("the retained claim source or executable annotations differ")
		}
	}
	var retained recallDispositionTerminal
	if decodeRecallDispositionJSON([]byte(claim.Metadata.Annotations["dispatch-loadtest/recall-terminal"]), &retained) != nil || retained.validate(i) != nil || !reflect.DeepEqual(retained, terminal) {
		return errors.New("the retained terminal annotation differs from the actual outcome receipt")
	}
	return nil
}

func recallDispositionUnused(ctx context.Context, i recallDispositionIdentity) error {
	type podSpec struct {
		Volumes []struct {
			Claim *struct {
				Name string `json:"claimName"`
			} `json:"persistentVolumeClaim"`
		} `json:"volumes"`
	}
	for _, resource := range []string{"pods", "jobs"} {
		k := kubeCampaignCluster{cfg: campaignConfig{Namespace: i.Namespace}}
		out, err := k.kubectl(ctx, "get", resource, "-o", "json")
		if err != nil {
			return errors.New("claim users cannot be established; preserve the volume")
		}
		var list struct {
			Items *[]struct {
				Spec struct {
					podSpec
					Template struct {
						Spec podSpec `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(out), &list) != nil || list.Items == nil {
			return errors.New("claim users have an uncertain Kubernetes inventory; preserve the volume")
		}
		for _, item := range *list.Items {
			spec := item.Spec.podSpec
			if resource == "jobs" {
				spec = item.Spec.Template.Spec
			}
			for _, volume := range spec.Volumes {
				if volume.Claim != nil && volume.Claim.Name == i.Claim {
					return errors.New("a pod or Job still references the retained claim; disposition never deletes a writer or collector")
				}
			}
		}
	}
	return nil
}

func deleteRecallDispositionClaim(ctx context.Context, i recallDispositionIdentity) error {
	options := struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		Preconditions struct {
			UID             string `json:"uid"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"preconditions"`
	}{APIVersion: "v1", Kind: "DeleteOptions"}
	options.Preconditions.UID, options.Preconditions.ResourceVersion = i.UID, i.ResourceVersion
	body, err := json.Marshal(options)
	if err != nil {
		return err
	}
	path := "/api/v1/namespaces/" + i.Namespace + "/persistentvolumeclaims/" + i.Claim
	cmd := exec.CommandContext(ctx, "kubectl", "-n", i.Namespace, "delete", "--raw", path, "-f", "-")
	cmd.Stdin = bytes.NewReader(body)
	if err := cmd.Run(); err != nil {
		return errors.New("conditional deletion was not acknowledged; retain operator state and resume to establish the original UID's status")
	}
	return nil
}

func writeRecallDispositionJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	file, err := os.CreateTemp(filepath.Dir(path), ".recall-disposition-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func recallDispose(ctx context.Context, state, operator, publicationPath string, att recallDispositionAttestation) error {
	collecting := ctx
	ctx, cancel := context.WithTimeout(collecting, recallDispositionBound)
	defer cancel()
	if err := os.MkdirAll(operator, 0o700); err != nil {
		return errors.New("cannot create persistent operator state")
	}
	if err := os.Chmod(operator, 0o700); err != nil {
		return errors.New("cannot protect persistent operator state")
	}
	lock, err := os.OpenFile(filepath.Join(operator, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return errors.New("cannot lock operator state")
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("this operator state is in use by another disposition command")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	input, _ := json.Marshal(att)
	inputHash := recallDispositionSHA256(input)
	journalPath := filepath.Join(operator, "journal.json")
	var journal recallDispositionJournal
	_, err = readRecallDispositionJSON(journalPath, &journal)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("operator journal cannot be read; preserve it and do not retry with a new operator directory")
	}
	resumed := err == nil
	if resumed {
		if journal.Schema != "recall-disposition-journal-v1" || journal.InputSHA256 != inputHash || !reflect.DeepEqual(journal.Attestation, att) || journal.Terminal.validate(att.Identity) != nil || journal.RequestedAt.IsZero() || (journal.Phase != "delete-requested" && journal.Phase != "delete-accepted" && journal.Phase != "confirmed" && journal.Phase != "published") {
			return errors.New("operator state belongs to another attestation or is invalid; never reuse it for a replacement")
		}
	} else {
		if err := recallDispositionRoot(ctx, state, att); err != nil {
			return err
		}
		collected, err := recollectRecallDisposition(collecting, state, att.Identity)
		if err != nil {
			return err
		}
		if collected {
			renewed, done := context.WithTimeout(collecting, recallDispositionBound)
			defer done()
			ctx = renewed
		}
		terminal, files, err := recallDispositionInputs(state, att)
		if err != nil {
			return err
		}
		claim, err := readRecallDispositionClaim(ctx, att.Identity)
		if err != nil {
			return err
		}
		if err := verifyRecallDispositionClaim(claim, att.Identity, terminal); err != nil {
			return err
		}
		if err := recallDispositionUnused(ctx, att.Identity); err != nil {
			return err
		}
		journal = recallDispositionJournal{Schema: "recall-disposition-journal-v1", InputSHA256: inputHash, Phase: "delete-requested", Attestation: att, Terminal: terminal, Files: files, RequestedAt: time.Now().UTC()}
		if err := writeRecallDispositionJSON(journalPath, journal); err != nil {
			return errors.New("cannot persist deletion intent; no deletion was requested")
		}
	}
	if journal.Phase == "delete-requested" || journal.Phase == "delete-accepted" {
		claim, err := readRecallDispositionClaim(ctx, att.Identity)
		if err != nil {
			return err
		}
		if claim != nil && claim.Metadata.UID == att.Identity.UID {
			if journal.Phase == "delete-accepted" || claim.Metadata.DeletionTimestamp != "" {
				return errors.New("deletion is pending confirmation; preserve the journal and resume without removing users or finalizers")
			}
			if err := verifyRecallDispositionClaim(claim, att.Identity, journal.Terminal); err != nil {
				return err
			}
			if err := recallDispositionUnused(ctx, att.Identity); err != nil {
				return err
			}
			if resumed {
				if err := recallDispositionRoot(ctx, state, att); err != nil {
					return fmt.Errorf("resuming: %w", err)
				}
			}
			if err := deleteRecallDispositionClaim(ctx, att.Identity); err != nil {
				return err
			}
			journal.Phase = "delete-accepted"
			if err := writeRecallDispositionJSON(journalPath, journal); err != nil {
				return errors.New("deletion was acknowledged but its acknowledgement could not be journaled; preserve operator state and resume")
			}
			claim, err = readRecallDispositionClaim(ctx, att.Identity)
			if err != nil {
				return err
			}
			if claim != nil && claim.Metadata.UID == att.Identity.UID {
				return errors.New("deletion is not yet confirmed; preserve operator state and resume")
			}
		}
		journal.Phase, journal.ConfirmedAt = "confirmed", time.Now().UTC()
		journal.Confirmation = "original claim absent after persisted conditional-deletion intent"
		if claim != nil {
			journal.Confirmation = "same-name claim has a different UID; original absent and replacement preserved"
		}
		if err := writeRecallDispositionJSON(journalPath, journal); err != nil {
			return errors.New("cannot persist original-UID absence; preserve operator state and resume before publishing a receipt")
		}
	}
	if journal.ConfirmedAt.IsZero() {
		return errors.New("operator state contains no confirmed original-UID absence")
	}
	receipt := recallDispositionReceipt{Schema: "recall-disposition-receipt-v1", Identity: journal.Attestation.Identity, RootIssue: journal.Attestation.RootIssue, RootLastUse: journal.Attestation.RootLastUse, PublicRecords: journal.Attestation.PublicRecords, Terminal: journal.Terminal, Files: journal.Files, ArtifactInventory: journal.Attestation.ArtifactInventory, RequestedAt: journal.RequestedAt, ConfirmedAt: journal.ConfirmedAt, Confirmation: journal.Confirmation, VerificationBoundary: recallDispositionBoundary, StorageReclaim: "Only original PVC absence is confirmed. Physical disk reclamation follows the existing storage class and is not verified by this receipt."}
	receiptPath := filepath.Join(operator, "receipt.json")
	if err := writeRecallDispositionJSON(receiptPath, receipt); err != nil {
		return errors.New("original-UID absence is journaled but writing the public receipt failed; preserve operator state and resume")
	}
	if journal.Phase != "published" {
		if publicationPath == "" {
			return exitStatusError{status: 5, err: fmt.Errorf("receipt publication is pending; %s is local output, not a durable Dispatch record; publish through dispatch artifact, verify the exact stored version, and resume with -publication", receiptPath)}
		}
		var publication recallDispositionPublication
		if _, err := readRecallDispositionJSON(publicationPath, &publication); err != nil {
			return errors.New("receipt publication attestation cannot be read; the confirmed deletion receipt remains recoverable")
		}
		data, err := os.ReadFile(receiptPath)
		if err != nil || publication.Schema != "recall-disposition-publication-v1" || !publication.WorkerVerifiedRecord || !recallDispositionPublicRef.MatchString(publication.Record.URI) || publication.Record.Version <= 0 || publication.Record.ContentSHA256 != "" || publication.ReceiptSHA256 != recallDispositionSHA256(data) {
			return errors.New("receipt publication is not verified for these exact receipt bytes and stored version; preserve operator state and retry publication, not deletion")
		}
		journal.Phase, journal.Publication = "published", &publication
		if err := writeRecallDispositionJSON(journalPath, journal); err != nil {
			return errors.New("cannot persist the worker's publication attestation; resume with the same exact record")
		}
	}
	if journal.Publication == nil {
		return errors.New("operator state lacks the worker's publication attestation")
	}
	_, err = fmt.Fprintf(os.Stdout, "Original claim UID absence confirmed; the worker attests receipt publication at %s version %d. %s\n", journal.Publication.Record.URI, journal.Publication.Record.Version, recallDispositionBoundary)
	return err
}
