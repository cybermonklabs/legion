package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	campaignRecordsSchema     = "loadgen-campaign-records/1"
	campaignRecordsMarkerFile = "records.json"
	campaignRecordsClaimBytes = 10 << 30
	campaignRecordsBound      = 15 * time.Minute
	campaignRecordsAttempts   = 2
	campaignRecordsSettled    = 50 * time.Millisecond
)

var (
	errCampaignRecordsLost  = errors.New("the campaign's records claim is missing, so its records are lost")
	errCampaignRecordsTaken = errors.New("another campaign process holds these records, so this one stops")
	errCampaignRecordsEmpty = errors.New("the claim holds no records yet")
)

var campaignRecordsTop = []string{campaignStateFile, "checks.json", campaignEstimateFile, "estimate.md", "estimate-plan.json", "estimate-plan.md", campaignHubGrowthFile,
	campaignDegradedFile, campaignDryRunCheckFile, "dry-run-stores.json", "instances-after.json", campaignResultFile, campaignPostDatabase, campaignPostStorage}

var campaignRecordsTrees = []string{"dumps", "inputs", "prices", "reports", "runs"}

const campaignCatalogDir = "inputs/catalog-snapshots"

func campaignRecordsKeep(rel string) bool {
	top, _, nested := strings.Cut(rel, "/")
	switch {
	case !nested:
		return slices.Contains(campaignRecordsTop, rel)
	case strings.HasPrefix(rel, campaignCatalogDir+"/"):
		return false
	case top == "dumps" && path.Base(path.Dir(rel)) == "carriers" && path.Ext(rel) == ".log":
		return false
	}
	return slices.Contains(campaignRecordsTrees, top)
}

type campaignRecordsFile struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

type campaignRecordsManifest struct {
	Schema     string                         `json:"schema"`
	Campaign   string                         `json:"campaign"`
	Generation int64                          `json:"generation"`
	Writer     string                         `json:"writer"`
	Files      map[string]campaignRecordsFile `json:"files"`
}

type campaignRecordsOwner struct {
	Campaign, Issue, StateDir, Image string
}

type campaignRecordsStore interface {
	Make(ctx context.Context, owner campaignRecordsOwner) error
	Owner(ctx context.Context) (campaignRecordsOwner, error)
	Open(ctx context.Context) (made bool, err error)
	Read(ctx context.Context, blobs string) ([]byte, error)
	Write(ctx context.Context, held string, manifest []byte, blobs map[string][]byte) error
	Stop(ctx context.Context) error
}

type campaignRecordsClaim struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type campaignRecordsMarker struct {
	Generation int64  `json:"generation"`
	SHA256     string `json:"sha256"`
	Sent       string `json:"sent_sha256,omitempty"`
}

type campaignRecordsSeen struct {
	file     campaignRecordsFile
	modified time.Time
	settled  bool
}

type campaignRecords struct {
	ctx      context.Context
	store    campaignRecordsStore
	dir      string
	campaign string
	writer   string
	held     campaignRecordsManifest
	heldSHA  string
	seen     map[string]campaignRecordsSeen
}

func newCampaignRecords(ctx context.Context, store campaignRecordsStore, dir, campaign string) *campaignRecords {
	return &campaignRecords{ctx: ctx, store: store, dir: dir, campaign: campaign, writer: rand.Text(), seen: map[string]campaignRecordsSeen{}}
}

func campaignRecordsName(campaign string) string { return campaign + "-records" }

func campaignRecordsSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r *campaignRecords) scan() (map[string]campaignRecordsFile, map[string][]byte, error) {
	known := map[string]bool{}
	for _, f := range r.held.Files {
		known[f.SHA256] = true
	}
	files, fresh := map[string]campaignRecordsFile{}, map[string][]byte{}
	err := filepath.WalkDir(r.dir, func(name string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && name != r.dir {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.dir, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == campaignCatalogDir || (rel != "." && !strings.Contains(rel, "/") && !slices.Contains(campaignRecordsTrees, rel)) {
				return fs.SkipDir
			}
			return nil
		}
		if !campaignRecordsKeep(rel) {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is no regular file, so it cannot be kept with the campaign's records", name)
		}
		info, err := d.Info()
		if err == nil {
			mode := uint32(info.Mode().Perm())
			if was := r.seen[rel]; was.settled && was.file.Size == info.Size() && was.modified.Equal(info.ModTime()) && known[was.file.SHA256] {
				was.file.Mode = mode
				files[rel] = was.file
				return nil
			}
			at := time.Now()
			var b []byte
			if b, err = os.ReadFile(name); err == nil {
				f := campaignRecordsFile{SHA256: campaignRecordsSHA(b), Size: int64(len(b)), Mode: mode}
				r.seen[rel] = campaignRecordsSeen{file: f, modified: info.ModTime(), settled: at.Sub(info.ModTime()) > campaignRecordsSettled}
				if files[rel] = f; !known[f.SHA256] {
					fresh[f.SHA256] = b
				}
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
	return files, fresh, err
}

func (r *campaignRecords) save() error {
	ctx, cancel := context.WithTimeout(r.ctx, campaignRecordsBound)
	defer cancel()
	var last error
	for attempt := range campaignRecordsAttempts {
		if attempt > 0 {
			if _, err := r.store.Open(ctx); err != nil {
				return r.unsaved(errors.Join(err, last))
			}
			if err := r.recognise(ctx); err != nil {
				return r.unsaved(err)
			}
		}
		files, fresh, err := r.scan()
		if err != nil {
			return r.unsaved(err)
		}
		if r.heldSHA != "" && r.held.Writer == r.writer && maps.Equal(files, r.held.Files) {
			return r.mark("")
		}
		if last = r.write(ctx, files, fresh); last == nil {
			return nil
		}
	}
	return r.unsaved(last)
}

func (r *campaignRecords) unsaved(err error) error {
	return fmt.Errorf("the campaign's records are not stored on the claim %s, so it does nothing that needs them: %w", campaignRecordsName(r.campaign), err)
}

func (r *campaignRecords) write(ctx context.Context, files map[string]campaignRecordsFile, fresh map[string][]byte) error {
	next := campaignRecordsManifest{Schema: campaignRecordsSchema, Campaign: r.campaign, Generation: r.held.Generation + 1, Writer: r.writer, Files: files}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	sum := campaignRecordsSHA(b)
	if err := r.mark(sum); err != nil {
		return err
	}
	if err := r.store.Write(ctx, r.heldSHA, b, fresh); err != nil {
		return err
	}
	r.held, r.heldSHA = next, sum
	return r.mark("")
}

func (r *campaignRecords) mark(sent string) error {
	return writeCampaignRecordsMarker(r.dir, campaignRecordsMarker{Generation: r.held.Generation, SHA256: r.heldSHA, Sent: sent})
}

func writeCampaignRecordsMarker(dir string, m campaignRecordsMarker) error {
	file := filepath.Join(dir, campaignRecordsMarkerFile)
	if err := writeIndentedJSON(file+".tmp", m); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

func (r *campaignRecords) current(ctx context.Context) (campaignRecordsManifest, string, error) {
	b, err := r.store.Read(ctx, "")
	if err != nil || b == nil {
		return campaignRecordsManifest{}, "", err
	}
	m, err := parseCampaignRecordsManifest(b, r.campaign)
	return m, campaignRecordsSHA(b), err
}

func parseCampaignRecordsManifest(b []byte, campaign string) (campaignRecordsManifest, error) {
	var m campaignRecordsManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("the records' manifest does not decode: %w", err)
	}
	if m.Schema != campaignRecordsSchema || m.Campaign != campaign {
		return m, fmt.Errorf("the records' manifest holds schema %q and campaign %q, not %q and %q", m.Schema, m.Campaign, campaignRecordsSchema, campaign)
	}
	for name, f := range m.Files {
		if !filepath.IsLocal(name) || !campaignRecordsKeep(name) || !recallArtifactHash.MatchString(f.SHA256) || f.Size < 0 {
			return m, fmt.Errorf("the records' manifest names %q, which is no file of a campaign's records", name)
		}
	}
	return m, nil
}

func (r *campaignRecords) recognise(ctx context.Context) error {
	m, sum, err := r.current(ctx)
	switch {
	case err != nil:
		return err
	case sum == r.heldSHA:
		return nil
	case m.Writer != r.writer:
		return fmt.Errorf("%w: the claim is at generation %d, written by %q, and this process last held generation %d", errCampaignRecordsTaken, m.Generation, m.Writer, r.held.Generation)
	}
	r.held, r.heldSHA = m, sum
	return nil
}

func (r *campaignRecords) adopt() error {
	ctx, cancel := context.WithTimeout(r.ctx, campaignRecordsBound)
	defer cancel()
	owner, err := r.store.Owner(ctx)
	if err != nil {
		return err
	}
	if owner.StateDir != r.dir {
		return wrongRecordsDir(r.campaign, owner.StateDir, r.dir)
	}
	if _, err := r.store.Open(ctx); err != nil {
		return err
	}
	m, sum, err := r.current(ctx)
	if err != nil {
		return err
	}
	marker, _, err := readStepFile[campaignRecordsMarker](filepath.Join(r.dir, campaignRecordsMarkerFile), "records marker", "a campaign's records marker", true)
	if err != nil {
		return err
	}
	if sum != marker.SHA256 && (marker.Sent == "" || sum != marker.Sent) {
		return fmt.Errorf("the claim %s holds generation %d of the campaign's records and %s was last stored at generation %d, so they differ: another process took the campaign up since; if it no longer runs, move %s away and resume with -campaign %s, which restores the claim's records",
			campaignRecordsName(r.campaign), m.Generation, r.dir, marker.Generation, r.dir, r.campaign)
	}
	r.held, r.heldSHA = m, sum
	return nil
}

func wrongRecordsDir(campaign, want, got string) error {
	return fmt.Errorf("the campaign %s's records are of the state directory %s, whose absolute paths its state holds: resume with -state %s, not %s", campaign, want, want, got)
}

func restoreCampaignRecords(ctx context.Context, store campaignRecordsStore, campaign, dir string, ready func(restored string, held campaignRecordsMarker) error) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	blobs, restored := filepath.Join(tmp, "blobs"), filepath.Join(tmp, "state")
	for _, d := range []string{blobs, restored} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return err
		}
	}
	b, err := store.Read(ctx, blobs)
	if err != nil {
		return err
	}
	if b == nil {
		return fmt.Errorf("%w: %s", errCampaignRecordsEmpty, campaignRecordsName(campaign))
	}
	m, err := parseCampaignRecordsManifest(b, campaign)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(m.Files)) {
		if err := restoreCampaignRecordsFile(filepath.Join(blobs, m.Files[name].SHA256), filepath.Join(restored, filepath.FromSlash(name)), m.Files[name]); err != nil {
			return fmt.Errorf("restoring %s: %w", name, err)
		}
	}
	if st, err := readCampaignState(restored); err != nil {
		return err
	} else if st.ID != campaign {
		return fmt.Errorf("the claim %s holds the state of the campaign %s, not of %s", campaignRecordsName(campaign), st.ID, campaign)
	}
	if err := ready(restored, campaignRecordsMarker{Generation: m.Generation, SHA256: campaignRecordsSHA(b)}); err != nil {
		return err
	}
	return os.Rename(restored, dir)
}

func restoreCampaignRecordsFile(blob, name string, f campaignRecordsFile) error {
	in, err := os.Open(blob)
	if err != nil {
		return fmt.Errorf("the claim's answer lacks its bytes: %w", err)
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(f.Mode).Perm())
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, sum), in)
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != f.SHA256 || n != f.Size {
		return fmt.Errorf("its stored bytes are %d with SHA-256 %s, not %d with %s", n, got, f.Size, f.SHA256)
	}
	return nil
}

func emptyCampaignDir(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return err == nil && len(entries) == 0, err
}

func campaignResumeCommand(dir, namespace, kubeContext, campaign string) string {
	return fmt.Sprintf("loadgen campaign -resume -state %s -namespace %s -context %s -campaign %s", dir, namespace, kubeContext, campaign)
}

func campaignRecordsDeleteCommand(namespace, campaign string) string {
	return fmt.Sprintf("loadgen campaign-records -namespace %s -campaign %s -delete", namespace, campaign)
}

func campaignRecordsText(b []byte) string {
	return string(bytes.Join(bytes.Fields(b), []byte(" ")))
}
