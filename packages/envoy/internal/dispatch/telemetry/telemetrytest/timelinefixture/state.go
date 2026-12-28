package timelinefixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// ReceiptFile is the file of a filled volume store (cmd/timelinevolumestate) that binds what its
// fill measured to the store's every other file.
const ReceiptFile = "receipt.json"

// Receipt is what the build of a filled volume store measured of its fill, in the same run that
// wrote the store, sealed with the store it wrote (Seal).
type Receipt struct {
	// ReadRows, Peak and Refreshes are measureTimelineVolumeRefreshes' VolumeFill.
	ReadRows, Peak, Refreshes int
	// StoredIssues are the issues issue_timeline_rows holds after the fill, Through its newest
	// checkpoint (max(through)), and Changes the rows of timeline_changes.
	StoredIssues int
	Through      string
	Changes      int
	// ChangesAgedBy is how far the build moved the changes back past the fill's hour, as a
	// control of the 30-day TTL (timelinevolumestate -age-changes); zero in the store a case uses.
	ChangesAgedBy string `json:",omitempty"`
	// Seal is the SHA-256 of the store's files (ArchiveDigest) and of every field above, so the
	// receipt fails against another store, and against its own store once a field is changed.
	Seal string
}

// sealOf is the seal of a receipt's fields with the digest of its store's files.
func sealOf(receipt Receipt, files string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "files %s\nReadRows %d\nPeak %d\nRefreshes %d\nStoredIssues %d\nThrough %q\nChanges %d\nChangesAgedBy %q\n",
		files, receipt.ReadRows, receipt.Peak, receipt.Refreshes, receipt.StoredIssues, receipt.Through, receipt.Changes, receipt.ChangesAgedBy))
	return hex.EncodeToString(sum[:])
}

// SealReceipt seals receipt with the store in dir, whose files must be final.
func SealReceipt(dir string, receipt *Receipt) error {
	files, err := ArchiveDigest(dir)
	if err != nil {
		return err
	}
	receipt.Seal = sealOf(*receipt, files)
	return nil
}

// ArchiveDigest is the SHA-256 of every file under dir but ReceiptFile: of each file's path
// under dir and its contents' SHA-256, in the order of the paths. A test's runfiles hold the store
// as a tree of links to the build action's files, so it follows dir and each link to a regular
// file, and refuses any other entry: a link to a directory, a device, a dangling link.
func ArchiveDigest(dir string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	var lines []string
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if relative == ReceiptFile {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is no regular file and no link to one (%s)", path, info.Mode().Type())
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		sum := sha256.New()
		if _, err := io.Copy(sum, file); err != nil {
			return err
		}
		lines = append(lines, strconv.Quote(filepath.ToSlash(relative))+" "+hex.EncodeToString(sum.Sum(nil))+"\n")
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("%s holds no file", dir)
	}
	slices.Sort(lines)
	whole := sha256.New()
	for _, line := range lines {
		_, _ = io.WriteString(whole, line)
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

// ReadReceipt reads the receipt of the filled volume store in dir, and fails unless its seal is
// that of its fields and of the store's files as they are now.
func ReadReceipt(t *testing.T, dir string) Receipt {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ReceiptFile))
	if err != nil {
		t.Fatalf("the filled volume store in %s has no receipt of its fill: %v", dir, err)
	}
	var receipt Receipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatalf("the receipt of the filled volume store in %s: %v", dir, err)
	}
	files, err := ArchiveDigest(dir)
	if err != nil {
		t.Fatalf("digest the filled volume store in %s: %v", dir, err)
	}
	if want := sealOf(receipt, files); receipt.Seal != want {
		t.Fatalf("the receipt of the filled volume store in %s has the seal %s, and its fields with the store there give %s: "+
			"the receipt is not this store's, or a field of it was changed", dir, receipt.Seal, want)
	}
	if receipt.ReadRows <= 0 || receipt.Peak <= 0 || receipt.Refreshes <= 0 {
		t.Fatalf("the receipt of the filled volume store in %s holds no measured fill: %+v", dir, receipt)
	}
	return receipt
}

// VolumeCheckpoint reads what the receipt holds of the store's stored timeline: the stored issues,
// the newest checkpoint and the change rows.
func VolumeCheckpoint(t *testing.T, store *telemetrytest.Store) (storedIssues int, through string, changes int) {
	t.Helper()
	return count(t, store, volumeStoredRows), store.Query(t, telemetrytest.Admin, "SELECT toString(max(through)) FROM events.issue_timeline_rows"),
		count(t, store, "SELECT count() FROM events.timeline_changes")
}

// staleSince is staleIssues' rule over changes, a subquery of timeline_changes' changed_at,
// project and issue_key.
func staleSince(changes string) string {
	return "SELECT uniqExact(c.project, c.issue_key) FROM " + changes + " AS c LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at " +
		"FROM events.issue_timeline_rows GROUP BY project, issue_key) AS s ON s.project = c.project AND s.issue_key = c.issue_key " +
		"WHERE (c.changed_at, toString(c.project), c.issue_key) >= (SELECT max(through) FROM events.issue_timeline_rows) " +
		"AND c.changed_at > s.computed_at - INTERVAL 10 SECOND SETTINGS join_use_nulls = 0"
}

// CheckRestoredVolume is the restore-equivalence gate of the filled volume store, restored
// (telemetrytest.Options.Restore) from dir on a server whose clock read restoreStarted before the
// restore began. It runs before a case's first action, and fails unless: the receipt is the
// store's (ReadReceipt); every refreshable view is held, and the query log holds no refresh insert
// into issue_timeline_rows since the restore began, so no refresh ran to hide a stale store; the
// store holds the receipt's stored issues, all 2,001, its checkpoint and its change rows; no
// changed issue lacks a stored row; no change lies at or after the checkpoint; and no issue is
// stale (staleIssues). Its control finds every changed issue stale under the same rule once each
// change takes the server's clock, as a restore that stamped the changes anew would: so a stamped
// store cannot pass it. It answers the receipt.
func CheckRestoredVolume(t *testing.T, store *telemetrytest.Store, dir, restoreStarted string) Receipt {
	t.Helper()
	started := time.Now()
	receipt := ReadReceipt(t, dir)
	if running := store.Query(t, telemetrytest.Admin, "SELECT view, status FROM system.view_refreshes WHERE database = 'events' AND status != 'Disabled'"); running != "" {
		t.Fatalf("the restored volume store's refreshable views are not all held: %q", running)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	if got := count(t, store, "SELECT count() FROM system.query_log WHERE event_time_microseconds >= toDateTime64('"+restoreStarted+"', 6, 'UTC') "+
		"AND query_kind = 'Insert' AND query LIKE 'INSERT INTO events.issue_timeline_rows%'"); got != 0 {
		t.Fatalf("the query log holds %d inserts into events.issue_timeline_rows since the volume store's restore began, want none", got)
	}
	storedIssues, through, changes := VolumeCheckpoint(t, store)
	if storedIssues != receipt.StoredIssues || storedIssues != volumeChangedIssues || through != receipt.Through || changes != receipt.Changes {
		t.Fatalf("the restored volume store holds %d stored issues, checkpoint %s and %d change rows; its receipt %d, %s and %d, and the fill changed %d issues",
			storedIssues, through, changes, receipt.StoredIssues, receipt.Through, receipt.Changes, volumeChangedIssues)
	}
	if got := count(t, store, "SELECT uniqExact(project, issue_key) FROM events.timeline_changes "+
		"WHERE (project, issue_key) NOT IN (SELECT project, issue_key FROM events.issue_timeline_rows FINAL)"); got != 0 {
		t.Fatalf("the restored volume store has %d changed issues without a stored row", got)
	}
	if got := count(t, store, "SELECT count() FROM events.timeline_changes WHERE (changed_at, toString(project), issue_key) >= "+
		"(SELECT max(through) FROM events.issue_timeline_rows)"); got != 0 {
		t.Fatalf("the restored volume store holds %d changes at or after its checkpoint %s, want none", got, through)
	}
	if stale := staleIssues(t, store); stale != 0 {
		t.Fatalf("the restored volume store has %d stale issues, want none", stale)
	}
	if got := count(t, store, staleSince("(SELECT now64(3, 'UTC') AS changed_at, project, issue_key FROM events.timeline_changes)")); got != volumeChangedIssues {
		t.Fatalf("control: with each change stamped by the server's clock, %d of the %d changed issues are stale, want all: the gate could not see a stamped store", got, volumeChangedIssues)
	}
	t.Logf("the restored volume store's gate took %s: receipt %+v", time.Since(started), receipt)
	return receipt
}
