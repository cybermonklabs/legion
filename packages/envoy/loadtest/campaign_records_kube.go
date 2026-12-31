package main

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed cluster/manifests/campaign-records-claim.yaml
var campaignRecordsClaimManifest string

//go:embed cluster/manifests/campaign-records-pod.yaml
var campaignRecordsPodManifest string

const (
	campaignRecordsRoot      = "/work/records"
	campaignRecordsRole      = "campaign-records"
	campaignRecordsNone      = "none"
	campaignRecordsPodReady  = 10 * time.Minute
	campaignRecordsPodGoneIn = 2 * time.Minute
)

const campaignRecordsWriteScript = `cd "$1" || exit 9
held=$2
stop() {
  cat >/dev/null
  rm -rf incoming
  printf 'refused %s\n' "$(printf '%s' "$*" | tr '\n' ' ')"
  exit 0
}
exec 9>>lock
flock -w 60 9 || stop "another write holds the claim's lock"
have=none
if [ -e manifest.json ]; then
  have=$(sha256sum <manifest.json) || stop "the stored manifest cannot be read"
  have=${have%% *}
fi
[ "$have" = "$held" ] || stop "the claim holds the manifest $have, not $held"
said=$(rm -rf incoming && mkdir -p incoming blobs 2>&1) || stop "the claim takes no write: $said"
said=$(tar -xf - -C incoming 2>&1) || stop "the write did not arrive whole: $said"
[ -s incoming/sums ] && [ -s incoming/names ] || stop "the write arrived with no list of its files"
(cd incoming && sha256sum --status -c sums) || stop "a file of the write arrived changed"
while read -r b; do
  [ -f "incoming/blobs/$b" ] || [ -f "blobs/$b" ] || stop "the claim lacks the bytes $b"
done <incoming/names
for b in incoming/blobs/*; do
  [ ! -f "$b" ] || mv -f "$b" blobs/ || stop "the claim did not keep $b"
done
said=$(sync -f . 2>&1) || stop "the claim did not flush: $said"
said=$( (mv -f incoming/manifest.json manifest.tmp && sync manifest.tmp && mv -f manifest.tmp manifest.json && sync -f .) 2>&1) || stop "the claim did not keep the manifest: $said"
have=$(sha256sum <manifest.json) || stop "the new manifest cannot be read"
printf 'stored %s\n' "${have%% *}"
ls blobs | grep -vxFf incoming/names | while read -r b; do rm -f "blobs/$b"; done
rm -rf incoming
`

const campaignRecordsReadScript = `cd "$1" || exit 9
if [ -e lock ]; then
  exec 9<lock
  flock -s -w 60 9 || exit 8
fi
if [ ! -e manifest.json ]; then
  echo none
elif [ "$2" = manifest ]; then
  sha256sum <manifest.json && cat manifest.json
else
  tar -cf - manifest.json blobs
fi
`

var campaignPodUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type kubeCampaignRecords struct {
	namespace string
	campaign  string
}

func (k kubeCampaignRecords) name() string { return campaignRecordsName(k.campaign) }

func (k kubeCampaignRecords) cluster() kubeCampaignCluster {
	return kubeCampaignCluster{cfg: campaignConfig{Namespace: k.namespace}}
}

func (k kubeCampaignRecords) kubectl(ctx context.Context, args ...string) (string, error) {
	return k.cluster().kubectl(ctx, args...)
}

func (k kubeCampaignRecords) create(ctx context.Context, manifest string, owner campaignRecordsOwner) error {
	if !recallKubeName.MatchString(k.namespace) || !recallKubeName.MatchString(k.name()) {
		return fmt.Errorf("the namespace %q or the campaign %q is no Kubernetes name", k.namespace, k.campaign)
	}
	creator := os.Getenv("POD_UID")
	if manifest == campaignRecordsClaimManifest && !campaignPodUID.MatchString(creator) {
		return fmt.Errorf("POD_UID %q is not the UID of the campaign's pod, which the claim %s names as its maker: give it from the pod's metadata.uid", creator, k.name())
	}
	fields := []string{"__CREATOR_POD__", creator, "__RECORDS_NAME__", k.name(), "__NAMESPACE__", k.namespace, "__RECORDS_CLAIM_BYTES__", strconv.FormatInt(campaignRecordsClaimBytes, 10)}
	for _, f := range [][2]string{{"__CAMPAIGN_ID__", owner.Campaign}, {"__CAMPAIGN_ISSUE__", owner.Issue}, {"__STATE_DIR__", owner.StateDir}, {"__RECORDS_IMAGE__", owner.Image}} {
		quoted, err := json.Marshal(f[1])
		if err != nil {
			return err
		}
		fields = append(fields, f[0], string(quoted))
	}
	cmd := exec.CommandContext(ctx, "kubectl", "-n", k.namespace, "create", "-f", "-")
	cmd.Stdin = strings.NewReader(strings.NewReplacer(fields...).Replace(manifest))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kubectl create of %s: %w: %s", k.name(), err, campaignRecordsText(out))
	}
	return nil
}

func (k kubeCampaignRecords) Make(ctx context.Context, owner campaignRecordsOwner) error {
	if err := k.create(ctx, campaignRecordsClaimManifest, owner); err != nil {
		return err
	}
	_, err := k.Open(ctx)
	return err
}

func (k kubeCampaignRecords) claim(ctx context.Context) (*recallDispositionClaim, error) {
	claim, err := readRecallDispositionClaim(ctx, recallDispositionIdentity{Namespace: k.namespace, Claim: k.name()})
	switch {
	case err != nil:
		return nil, fmt.Errorf("reading the claim %s: %w", k.name(), err)
	case claim == nil:
		return nil, fmt.Errorf("%w: %s", errCampaignRecordsLost, k.name())
	case claim.Metadata.Labels["dispatch-loadtest/role"] != campaignRecordsRole || claim.Metadata.Annotations["dispatch-loadtest/campaign"] != k.campaign:
		return nil, fmt.Errorf("the claim %s is not the records of the campaign %s", k.name(), k.campaign)
	}
	return claim, nil
}

func (k kubeCampaignRecords) UID(ctx context.Context, claim string) (string, error) {
	found, err := readRecallDispositionClaim(ctx, recallDispositionIdentity{Namespace: k.namespace, Claim: claim})
	if err != nil || found == nil {
		return "", err
	}
	return found.Metadata.UID, nil
}

func (k kubeCampaignRecords) Owner(ctx context.Context) (campaignRecordsOwner, error) {
	claim, err := k.claim(ctx)
	if err != nil {
		return campaignRecordsOwner{}, err
	}
	a := claim.Metadata.Annotations
	return campaignRecordsOwner{Campaign: a["dispatch-loadtest/campaign"], Issue: a["dispatch-loadtest/issue"], StateDir: a["dispatch-loadtest/state-dir"], Image: a["dispatch-loadtest/image"]}, nil
}

func (k kubeCampaignRecords) Open(ctx context.Context) (bool, error) {
	owner, err := k.Owner(ctx)
	if err != nil {
		return false, err
	}
	found, ready, err := k.podState(ctx)
	if err != nil || ready {
		return false, err
	}
	if found {
		if err := k.cluster().deleteUntilGone(ctx, campaignRecordsPodGoneIn, "pod", k.name(), "--grace-period=0", "--force"); err != nil {
			return false, err
		}
	}
	if err := k.create(ctx, campaignRecordsPodManifest, owner); err != nil {
		return false, err
	}
	bound, stop := context.WithTimeout(ctx, campaignRecordsPodReady)
	defer stop()
	for {
		found, ready, err := k.podState(bound)
		switch {
		case err != nil || ready:
			return true, err
		case !found:
			return true, fmt.Errorf("the pod %s was deleted before it was ready", k.name())
		case !sleepUntil(bound, time.Now().Add(campaignKubeLook)):
			return true, fmt.Errorf("the pod %s was not ready within %s", k.name(), campaignRecordsPodReady)
		}
	}
}

func (k kubeCampaignRecords) podState(ctx context.Context) (found, ready bool, err error) {
	out, err := k.kubectl(ctx, "get", "pod", k.name(), "--ignore-not-found", "-o", "json")
	if err != nil || out == "" {
		return false, false, err
	}
	var pod struct {
		Metadata struct {
			DeletionTimestamp string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &pod); err != nil {
		return true, false, fmt.Errorf("the pod %s: %w", k.name(), err)
	}
	for _, cond := range pod.Status.Conditions {
		ready = ready || cond.Type == "Ready" && cond.Status == "True" && pod.Metadata.DeletionTimestamp == ""
	}
	return true, ready, nil
}

func (k kubeCampaignRecords) exec(ctx context.Context, script string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "kubectl", append([]string{"-n", k.namespace, "exec", "-i", k.name(), "-c", "records", "--", "/bin/sh", "-c", script, "records", campaignRecordsRoot}, args...)...)
}

func (k kubeCampaignRecords) Write(ctx context.Context, held string, manifest []byte, blobs map[string][]byte) error {
	in, err := campaignRecordsArchive(manifest, blobs)
	if err != nil {
		return err
	}
	if held == "" {
		held = campaignRecordsNone
	}
	cmd := k.exec(ctx, campaignRecordsWriteScript, held)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = in, &stderr
	out, err := cmd.Output()
	if status, detail, _ := strings.Cut(strings.TrimSpace(string(out)), " "); status == "refused" {
		return errors.New(detail)
	} else if want := campaignRecordsSHA(manifest); err != nil || status != "stored" || detail != want {
		return fmt.Errorf("the write to %s was not acknowledged with the manifest's SHA-256 %s: %q: %w", k.name(), want, campaignRecordsText(out), errors.Join(err, errors.New(campaignRecordsText(stderr.Bytes()))))
	}
	return nil
}

func campaignRecordsArchive(manifest []byte, blobs map[string][]byte) (io.Reader, error) {
	var m campaignRecordsManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, err
	}
	var names, sums strings.Builder
	named := map[string]bool{}
	for _, f := range m.Files {
		if !named[f.SHA256] {
			named[f.SHA256] = true
			names.WriteString(f.SHA256 + "\n")
		}
	}
	fmt.Fprintf(&sums, "%s  manifest.json\n", campaignRecordsSHA(manifest))
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	at := time.Now()
	add := func(name string, b []byte) error {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(b)), ModTime: at}); err != nil {
			return err
		}
		_, err := w.Write(b)
		return err
	}
	for _, sum := range slices.Sorted(maps.Keys(blobs)) {
		fmt.Fprintf(&sums, "%s  blobs/%s\n", sum, sum)
		if err := add("blobs/"+sum, blobs[sum]); err != nil {
			return nil, err
		}
	}
	for _, f := range []struct{ name, text string }{{"names", names.String()}, {"sums", sums.String()}, {"manifest.json", string(manifest)}} {
		if err := add(f.name, []byte(f.text)); err != nil {
			return nil, err
		}
	}
	return &out, w.Close()
}

func (k kubeCampaignRecords) Read(ctx context.Context, blobs string) ([]byte, error) {
	if blobs != "" {
		return k.readBlobs(ctx, blobs)
	}
	cmd := k.exec(ctx, campaignRecordsReadScript, "manifest")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading the records' manifest on %s: %w: %s", k.name(), err, campaignRecordsText(stderr.Bytes()))
	}
	first, manifest, _ := bytes.Cut(out, []byte("\n"))
	if string(first) == campaignRecordsNone {
		return nil, nil
	}
	if sum, _, _ := strings.Cut(string(first), " "); sum != campaignRecordsSHA(manifest) {
		return nil, fmt.Errorf("the records' manifest on %s did not arrive whole", k.name())
	}
	return manifest, nil
}

func (k kubeCampaignRecords) readBlobs(ctx context.Context, dir string) ([]byte, error) {
	cmd := k.exec(ctx, campaignRecordsReadScript, "all")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	manifest, readErr := unpackCampaignRecords(out, dir)
	_, drainErr := io.Copy(io.Discard, out)
	if err := errors.Join(cmd.Wait(), readErr, drainErr); err != nil {
		return nil, fmt.Errorf("the records on %s did not arrive whole: %w: %s", k.name(), err, campaignRecordsText(stderr.Bytes()))
	}
	return manifest, nil
}

func unpackCampaignRecords(in io.Reader, dir string) ([]byte, error) {
	first := make([]byte, len(campaignRecordsNone)+1)
	n, err := io.ReadFull(in, first)
	if err != nil {
		return nil, err
	}
	if string(first) == campaignRecordsNone+"\n" {
		return nil, nil
	}
	var manifest []byte
	r := tar.NewReader(io.MultiReader(bytes.NewReader(first[:n]), in))
	for {
		h, err := r.Next()
		if err == io.EOF {
			if manifest == nil {
				err = errors.New("no manifest arrived")
			} else {
				err = nil
			}
			return manifest, err
		}
		if err != nil {
			return nil, err
		}
		blob := strings.TrimPrefix(h.Name, "blobs/")
		switch {
		case h.Typeflag == tar.TypeDir:
		case h.Name == "manifest.json":
			if manifest, err = io.ReadAll(r); err != nil {
				return nil, err
			}
		case blob != h.Name && recallArtifactHash.MatchString(blob):
			f, err := os.Create(filepath.Join(dir, blob))
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(f, r)
			if err := errors.Join(err, f.Close()); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("the claim holds %q, which is no part of a campaign's records", h.Name)
		}
	}
}

func (k kubeCampaignRecords) Stop(ctx context.Context) error {
	return k.cluster().deleteUntilGone(ctx, campaignRecordsPodGoneIn, "pod", k.name())
}
