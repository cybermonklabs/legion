package mergebotgithub

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The build service's producer published this packet (INFRA-6469). It is read as published, only
// after its SHA-256 matches the digest its publisher gave. Their GitHub and service
// identities, command clocks and store are simulated: no packet licenses an authenticated
// result on its own, so a pass here shows the reader handles a well-formed, custody-bound receipt,
// not that one reaches it.
const (
	// ownCILegionPacket holds a split and an unsplit run of this repository's own shape, each read by
	// a later observer attempt than the one that submitted its work.
	ownCILegionPacket       = "testdata/own-ci-receipt/legion-checked-specimens.zip"
	ownCILegionPacketSHA256 = "14cc376f5ca8e63828b9363a6c53910e6c0a27f839554584c25e86f92498878b"
)

func ownCIPacket(t *testing.T, path, digest string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := ownCIDigest(data); got != digest {
		t.Fatalf("%s has SHA-256 %s, not the published %s; it is not read", path, got, digest)
	}
	return data
}

func ownCIZipMembers(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]byte{}
	for _, file := range archive.File {
		opened, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		members[file.Name], err = io.ReadAll(opened)
		if err != nil {
			t.Fatal(err)
		}
		_ = opened.Close()
	}
	return members
}

func ownCIDigestIs(t *testing.T, name string, data []byte, digest string) {
	t.Helper()
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("%s does not have the SHA-256 %s its packet's index gives", name, digest)
	}
}

func ownCIWantOf(t *testing.T, binding []byte) ownCIReceiptRun {
	t.Helper()
	var b ownCIBinding
	if err := json.Unmarshal(binding, &b); err != nil {
		t.Fatal(err)
	}
	return ownCIReceiptRun{repository: b.Repository, repositoryID: b.RepositoryID, run: b.Run, attempt: b.Attempt, job: b.Job}
}

// TestOwnCIReceiptVerdictReadsTheLegionSpecimens reads the split and the unsplit run of this
// repository's shape as the observer attempt read them: the receipt names the binding of the attempt
// that submitted the work, and the observer's binding differs from it only in its attempt, job and
// deadline. With the producer's custody each passes; without it each is unknown. The same bytes,
// handed over wrongly, are unknown too: the observer's binding as the original, no observer binding
// for a later attempt, the other run's binding, a read for another repository, and a binding of the
// same fields in other bytes, which the receipt's digest does not name.
func TestOwnCIReceiptVerdictReadsTheLegionSpecimens(t *testing.T) {
	t.Parallel()
	files := ownCIZipMembers(t, ownCIPacket(t, ownCILegionPacket, ownCILegionPacketSHA256))
	var index struct {
		Cases map[string]struct {
			Files    map[string]string `json:"files"`
			Observer struct {
				Attempt int   `json:"attempt"`
				Job     int64 `json:"job"`
			} `json:"observer"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(files["index.json"], &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Cases) != 2 {
		t.Fatalf("the packet holds %d cases, want split and unsplit", len(index.Cases))
	}
	other := map[string]string{"split": "unsplit", "unsplit": "split"}
	for name, c := range index.Cases {
		for file, digest := range c.Files {
			ownCIDigestIs(t, name+"/"+file, files[name+"/"+file], digest)
		}
		receipt, binding, observer := files[name+"/ci-route-receipt.json"], files[name+"/ci-route-binding.json"], files[name+"/github-observer-binding.json"]
		want := ownCIWantOf(t, binding)
		want.attempt, want.job = c.Observer.Attempt, c.Observer.Job
		elsewhere := want
		elsewhere.repository = "example/ci-receipt-fixture"
		for _, row := range []struct {
			name     string
			want     ownCIReceiptRun
			evidence ownCIReceiptEvidence
			state    mergebot.OwnCIState
			why      string
		}{
			{"custody_bound", want, ownCIReceiptEvidence{receipt: receipt, binding: binding, observer: observer, custody: true}, mergebot.OwnCIPassed, ""},
			{"without_custody", want, ownCIReceiptEvidence{receipt: receipt, binding: binding, observer: observer}, mergebot.OwnCIUnread, "service_custody"},
			{"observer_as_original", want, ownCIReceiptEvidence{receipt: receipt, binding: observer, observer: observer, custody: true}, mergebot.OwnCIUnread, "service_binding"},
			{"no_observer_binding", want, ownCIReceiptEvidence{receipt: receipt, binding: binding, custody: true}, mergebot.OwnCIUnread, "service_run"},
			{"the_other_runs_binding", want, ownCIReceiptEvidence{receipt: receipt, binding: files[other[name]+"/ci-route-binding.json"], observer: observer, custody: true}, mergebot.OwnCIUnread, "service_binding"},
			{"read_for_another_repository", elsewhere, ownCIReceiptEvidence{receipt: receipt, binding: binding, observer: observer, custody: true}, mergebot.OwnCIUnread, "service_run"},
			{"no_receipt", want, ownCIReceiptEvidence{binding: binding, observer: observer, custody: true}, mergebot.OwnCIUnread, "service_receipt"},
			{"a_binding_of_the_same_fields_and_other_bytes", want, ownCIReceiptEvidence{receipt: receipt, binding: append(bytes.Clone(binding), ' '), observer: observer, custody: true}, mergebot.OwnCIUnread, "service_binding"},
		} {
			if state, why := ownCIReceiptVerdict(row.want, row.evidence); state != row.state || why != row.why {
				t.Errorf("%s %s: verdict %s %q, want %s %q", name, row.name, state, why, row.state, row.why)
			}
		}
	}
}
