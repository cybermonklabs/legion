package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func runRecallObserve(args []string) error {
	fs := newCommandFlagSet("recall-observe", "-state <persistent directory> -request <json> | -state <directory> -resume | -writer-backend -request <writer json> -private <claim>",
		`Runs one measurement-only observation on an existing frozen ten-times shape-A copy.
This command creates no copy, clone, replay or campaign run and gives no recall verdict.
-request is strict recall-observe-command-v1 JSON. It names repo, command, inputs,
build_lock, head, main, goarch, namespace, image, cluster_sh, loadgen, attempt,
instance_file, copy_file, prepare_file, derive_file, run_file, verbs_file, table,
approved_until, production_address, instance_prefix, neighbour_prefix, cache,
claim_bytes, evidence_bytes, storage_class,
values and bounds. See cloudsql-shapes.md for the input records and all ten bounds.
Only the n4-48 table entry (Enterprise N4 48/384, Hyperdisk Balanced, Dispatch alone,
layout A) is admitted; actual instance disk provisioning and saved copy/freeze must match.

The journal is persistent mode-0700 worker state outside every working copy. -resume
recovers its SAME original PVC UID and never creates another observation. Once terminal
receipts are durable, retries collect only, including bounded collection after host expiry.
Private output and backend identities remain on the retained claim; local private
collection is disposable staging, not durable custody.
Unknown or running backends retain the host hold without extending its approved lifetime.
Only validated O lines and non-private observation, terminal and collection receipts are
public. Exit 0 means manifest finished (possibly unavailable units), never recall success;
5 means incomplete/collection/cleanup or backend hold, 3 is preread input refusal and 2
is identity/output setup failure. Null/unknown counts are not zero, and ordinary-filter
rows count selected filter cases, not sampled-row cardinality.
The existing writer, after the producer's internal deadline and the cooperative stop and
bounded escalation, reads its own backend_identity records and pg_stat_activity through its
existing scratch login, rechecks PID, backend_start, database, user and application_name in
each guarded cancel or terminate statement, and persists private per-backend receipts to
outcome/monitor.json before it exits (-writer-backend runs only inside that writer). No
other pod, login or grant confirms backends. Writer or pod loss before that receipt leaves
every backend unknown: the host stays held, the claim retained, and recovery collects only.

The real-cluster path always returns errRecallCustody before staging, building or any
Kubernetes/database operation. Reader authorization, source/image/executable binding,
independent review, host fit and lifetime prerequisites are not waived by this source.`)
	state := fs.String("state", "", "persistent observation journal directory outside working copies (required)")
	input := fs.String("request", "", "strict recall-observe-command-v1 JSON input; required for a new attempt")
	resume := fs.Bool("resume", false, "recover the same journal and collect; never start another observation")
	writer := fs.Bool("writer-backend", false, "inside the existing writer only: confirm its recorded backends and persist private receipts")
	private := fs.String("private", "", "with -writer-backend: the writer's retained claim mount")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *writer {
		if fs.NArg() != 0 || *state != "" || *resume || *input == "" || *private == "" {
			return errors.New("-writer-backend takes only -request and -private")
		}
		return runRecallObserveWriterBackend(context.Background(), *input, *private)
	}
	if fs.NArg() != 0 || *state == "" || *private != "" || (*resume && *input != "") || (!*resume && *input == "") {
		return errors.New("supply -state and either -request or -resume, with no positional arguments")
	}
	if *resume {
		_, err := recallObserve(context.Background(), *state, recallObserveRequest{}, true, &kubeRecallObserve{dir: *state}, os.Stdout)
		return err
	}
	request, err := prepareRecallObserveRequest(*input, time.Now())
	if err != nil {
		return err
	}
	_, err = recallObserve(context.Background(), *state, request, false, &kubeRecallObserve{dir: *state}, os.Stdout)
	return err
}

type recallObserveCommand struct {
	Schema string `json:"schema"`
	recallObserveRequest
	InstanceFile string `json:"instance_file"`
	CopyFile     string `json:"copy_file"`
	PrepareFile  string `json:"prepare_file"`
	RunFile      string `json:"run_file"`
	DeriveFile   string `json:"derive_file"`
	VerbsFile    string `json:"verbs_file"`
	Table        string `json:"table"`
}

func prepareRecallObserveRequest(path string, now time.Time) (recallObserveRequest, error) {
	var input recallObserveCommand
	if _, err := readRecallDispositionJSON(path, &input); err != nil {
		return recallObserveRequest{}, errors.New("cannot read strict observation request")
	}
	r := input.recallObserveRequest
	if input.Schema != "recall-observe-command-v1" {
		return r, errors.New("request is not recall-observe-command-v1")
	}
	if r.ClaimUID != "" {
		return r, errors.New("request cannot supply an existing claim UID")
	}
	r.Schema = "recall-observe-request-v1"
	r.InputSHA256 = map[string]string{}
	read := func(path string, value any) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		r.InputSHA256[filepath.Base(path)] = recallDispositionSHA256(data)
		return json.Unmarshal(data, value)
	}
	var instance map[string]json.RawMessage
	if err := read(input.InstanceFile, &instance); err != nil {
		return r, errors.New("cannot read actual instance record")
	}
	for name, target := range map[string]*string{"name": &r.Instance.Name, "address": &r.Instance.Address, "secret": &r.Instance.Secret, "tier": &r.Instance.Tier, "edition": &r.Instance.Edition, "dataDiskType": &r.Instance.DiskType} {
		if json.Unmarshal(instance[name], target) != nil || *target == "" {
			return r, errors.New("actual instance record is missing an identity or setting")
		}
	}
	for name, target := range map[string]*int64{"dataDiskSizeGb": &r.Instance.DiskGB, "dataDiskProvisionedIops": &r.Instance.IOPS, "dataDiskProvisionedThroughput": &r.Instance.Throughput} {
		var number json.Number
		if json.Unmarshal(instance[name], &number) != nil {
			return r, errors.New("actual instance disk provisioning is missing")
		}
		value, err := strconv.ParseInt(string(number), 10, 64)
		if err != nil || value <= 0 {
			return r, errors.New("actual instance disk provisioning is invalid")
		}
		*target = value
	}
	if json.Unmarshal(instance["dataCacheEnabled"], &r.Instance.DataCache) != nil {
		return r, errors.New("actual instance cache setting is unknown")
	}
	var verbs []struct {
		Verb string   `json:"verb"`
		Args []string `json:"args"`
		Exit *int     `json:"exit"`
	}
	if err := read(input.VerbsFile, &verbs); err != nil {
		return r, errors.New("actual host clone verb record is required")
	}
	var hostSource string
	lifetimeBound := false
	for _, verb := range verbs {
		if verb.Verb != "clone" || len(verb.Args) != 3 || verb.Exit == nil || *verb.Exit != 0 {
			continue
		}
		prefix := r.InstancePrefix + verb.Args[1] + "-"
		expiry, err := time.Parse(time.RFC3339, verb.Args[2])
		if err == nil && strings.HasPrefix(r.Instance.Name, prefix) && len(strings.TrimPrefix(r.Instance.Name, prefix)) == 6 && !r.ApprovedUntil.After(expiry) {
			lifetimeBound = true
			hostSource = verb.Args[0]
		}
	}
	if !lifetimeBound {
		return r, errors.New("approved observation lifetime exceeds or is absent from the saved host clone deadline")
	}
	r.ApprovedUntil = r.ApprovedUntil.UTC()
	table, err := readShapeTable(input.Table)
	if err != nil {
		return r, err
	}
	shape, ok := table.shape("n4-48")
	if !ok {
		return r, errors.New("shape table has no n4-48 entry")
	}
	if err := recallObserveShapeBinding(shape, r.Instance); err != nil {
		return r, err
	}
	var copy copyRecord
	if err := read(input.CopyFile, &copy); err != nil || copy.Schema != copySchema || copy.Multiple != 10 || copy.ReadyAt == nil || copy.ReadyAt.After(now) {
		return r, errors.New("saved copy must be ready at actual multiple exactly 10")
	}
	var prepare struct {
		Instance struct {
			Name string `json:"name"`
		} `json:"instance"`
		FrozenAt    time.Time `json:"frozen_at"`
		GuardBefore string    `json:"guard_before"`
		GuardAfter  string    `json:"guard_after"`
		Mark        struct {
			Instance string `json:"instance"`
		} `json:"mark"`
	}
	if err := read(input.PrepareFile, &prepare); err != nil || prepare.FrozenAt.IsZero() || prepare.FrozenAt.After(now) || prepare.GuardBefore != "passed" || prepare.GuardAfter != "passed" || prepare.Instance.Name == "" || prepare.Mark.Instance != prepare.Instance.Name {
		return r, errors.New("saved prepare guard, source instance and freeze do not bind the copy")
	}
	var run struct {
		Copy string `json:"copy"`
	}
	if err := read(input.RunFile, &run); err != nil || run.Copy != hostSource {
		return r, errors.New("saved host run differs from its actual clone source")
	}
	if hostSource != copy.Clone.Instance {
		var derived struct {
			Prepared string `json:"prepared"`
			Instance struct {
				Name string `json:"name"`
			} `json:"instance"`
		}
		if err := read(input.DeriveFile, &derived); err != nil || derived.Prepared != copy.Clone.Instance || derived.Instance.Name != hostSource || prepare.Instance.Name != copy.Clone.Instance {
			return r, errors.New("actual derived source does not bind the host to the saved ten-times prepared copy")
		}
	} else if prepare.Instance.Name != copy.Clone.Instance {
		return r, errors.New("prepared instance differs from saved copy")
	}
	r.FrozenAt = prepare.FrozenAt.UTC()
	for _, raw := range []string{r.Instance.Address, r.ProductionAddress} {
		address, err := netip.ParseAddr(raw)
		if err != nil || address.Zone() != "" {
			return r, errors.New("observation addresses must be unzoned IP addresses")
		}
	}
	for _, path := range []string{r.Repo, r.Command, r.BuildLock, r.ClusterSh, r.Loadgen} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return r, errors.New("observation repository, source, lock and command paths must be absolute")
		}
	}
	content, files, err := preparedRecallFiles(r.Command, r.Inputs)
	if err != nil {
		return r, err
	}
	if r.ContentVersion != content || r.FileVersion != recallVersionHash(files) {
		return r, errors.New("actual observation source does not match both requested source identities")
	}
	r.SourceFiles = files
	for name, value := range r.Values {
		if !recallObserveToken.MatchString(name) || value == "" || strings.ContainsAny(value, "\r\n") {
			return r, errors.New("invalid observation production-constant input")
		}
		if !observationOneOf(name, campaignCheckNames()...) {
			return r, fmt.Errorf("observation takes production constants only, not %s", name)
		}
	}
	for _, name := range campaignCheckNames() {
		if r.Values[name] == "" {
			return r, fmt.Errorf("observation production constant %s is required", name)
		}
	}
	return r, r.validate(now)
}

func stageRecallObservation(ctx context.Context, dir string, r *recallObserveRequest) error {
	c := campaign{dir: dir, st: &campaignState{Config: campaignConfig{Repo: r.Repo, BaseCommit: r.Main, RecallGOARCH: r.GOARCH, RecallBuildLock: r.BuildLock}}}
	v := campaignRecallVersion{Command: r.Command, Inputs: r.Inputs, ContentVersion: r.ContentVersion, Files: r.SourceFiles, Hash: r.FileVersion}
	stage, binary, err := c.preparedRecallStage(ctx, r.Head, &v)
	if err != nil {
		return err
	}
	r.Stage, r.BinarySHA256 = stage, binary
	return nil
}
