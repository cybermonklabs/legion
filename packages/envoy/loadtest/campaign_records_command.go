package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func runCampaignRecords(args []string) error {
	fs := newCommandFlagSet("campaign-records", "-namespace <namespace> -campaign <id> -out <dir> | -namespace <namespace> -campaign <id> -delete [-disposed <operator dir> ...]",
		`Reads or deletes the records a campaign keeps off its pod, on the claim <id>-records.
-out restores them into a directory that is empty or absent, each file's SHA-256 checked, and changes
nothing on the claim: to read a campaign, to compare two, or, with -out the campaign's own -state
path, for recall-dispose. It makes the records' pod where none runs, and deletes the pod it made.
-delete deletes the records' pod and claim, those two alone, never an attempt's evidence claim. It
refuses, naming each, while an attempt's evidence claim that the records name is in the namespace or
has no recorded deletion: recall-dispose's -operator-state directory of that claim, its journal
published, given as -disposed.`)
	namespace := fs.String("namespace", "", "the campaign's namespace (required)")
	id := fs.String("campaign", "", "the campaign's ID, as its start printed it (required)")
	out := fs.String("out", "", "the empty or absent directory the records are restored into")
	remove := fs.Bool("delete", false, "delete the records' pod and claim, once every attempt claim they name has a recorded deletion")
	var disposed repeatedValues
	fs.Var(&disposed, "disposed", "with -delete, recall-dispose's -operator-state directory of one attempt claim the records name (repeated)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() != 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *namespace == "" || *id == "":
		return errors.New("-namespace and -campaign are required")
	case (*out == "") != *remove:
		return errors.New("give one of -out DIR and -delete")
	case len(disposed) > 0 && !*remove:
		return errors.New("-disposed goes with -delete")
	}
	ctx, cancel := context.WithTimeout(context.Background(), campaignRecordsBound)
	defer cancel()
	k := kubeCampaignRecords{namespace: *namespace, campaign: *id}
	if *remove {
		if err := deleteCampaignRecords(ctx, k, disposed); err != nil {
			return err
		}
		_, err := fmt.Fprintf(os.Stdout, "deleted the pod and the claim %s\n", k.name())
		return err
	}
	dir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err := copyCampaignRecords(ctx, k, dir); err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout, "restored the records of the campaign %s into %s\n", *id, dir)
	return err
}

func copyCampaignRecords(ctx context.Context, k kubeCampaignRecords, dir string) (err error) {
	empty, err := emptyCampaignDir(dir)
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("%s is not empty: give -out an empty or absent directory", dir)
	}
	made, err := k.Open(ctx)
	if made {
		defer func() { err = errors.Join(err, k.Stop(ctx)) }()
	}
	if err != nil {
		return err
	}
	return restoreCampaignRecords(ctx, k, k.campaign, dir, func(string, campaignRecordsMarker) error { return nil })
}

func deleteCampaignRecords(ctx context.Context, k kubeCampaignRecords, disposed []string) error {
	tmp, err := os.MkdirTemp("", "campaign-records-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	dir := filepath.Join(tmp, "state")
	var claims []string
	switch err := copyCampaignRecords(ctx, k, dir); {
	case errors.Is(err, errCampaignRecordsEmpty):
	case err != nil:
		return err
	default:
		st, err := readCampaignState(dir)
		if err != nil {
			return err
		}
		claims = attemptClaims(st)
	}
	remaining, err := retainedAttemptClaims(ctx, k, claims, disposed)
	if err != nil {
		return err
	}
	if len(remaining) > 0 {
		return fmt.Errorf("the records %s stay, since they name attempt claims with no recorded deletion: %s", k.name(), strings.Join(remaining, "; "))
	}
	if err := k.Stop(ctx); err != nil {
		return err
	}
	claim, err := k.claim(ctx)
	if err != nil {
		return err
	}
	if err := deleteRecallDispositionClaim(ctx, recallDispositionIdentity{Namespace: k.namespace, Claim: k.name(), UID: claim.Metadata.UID, ResourceVersion: claim.Metadata.ResourceVersion}); err != nil {
		return fmt.Errorf("deleting the claim %s: %w", k.name(), err)
	}
	_, err = k.kubectl(ctx, "wait", "--for=delete", "pvc/"+k.name(), "--timeout="+campaignRecordsPodGoneIn)
	return err
}

func attemptClaims(st *campaignState) []string {
	var claims []string
	for _, j := range st.Jobs {
		if claim := argAfterFlag(j.Args, "--check-claim"); claim != "" && !slices.Contains(claims, claim) {
			claims = append(claims, claim)
		}
	}
	return claims
}

func retainedAttemptClaims(ctx context.Context, k kubeCampaignRecords, claims, disposed []string) ([]string, error) {
	recorded := map[string]bool{}
	for _, dir := range disposed {
		var journal recallDispositionJournal
		if _, err := readRecallDispositionJSON(filepath.Join(dir, "journal.json"), &journal); err != nil {
			return nil, fmt.Errorf("-disposed %s holds no recall-dispose journal: %w", dir, err)
		}
		i := journal.Attestation.Identity
		if journal.Schema != "recall-disposition-journal-v1" || i.Campaign != k.campaign || i.Namespace != k.namespace || !slices.Contains(claims, i.Claim) {
			return nil, fmt.Errorf("-disposed %s records the deletion of the claim %s of the campaign %s in %s, which these records do not name", dir, i.Claim, i.Campaign, i.Namespace)
		}
		recorded[i.Claim] = journal.Phase == "published" && !journal.ConfirmedAt.IsZero() && journal.Publication != nil
	}
	var remaining []string
	for _, name := range claims {
		found, err := k.kubectl(ctx, "get", "pvc", name, "--ignore-not-found", "-o", "name")
		switch {
		case err != nil:
			return nil, err
		case found != "":
			remaining = append(remaining, name+" is in the namespace")
		case !recorded[name]:
			remaining = append(remaining, name+" is gone with no published deletion given as -disposed")
		}
	}
	return remaining, nil
}
