package docs

// Throwaway for INFRA-7437: the loss lines each lossy write logs, built once at the base without the
// cut (454ca430) and once at the window head (bfbaecb9), whose outputs are compared. Never
// committed. It prints ids, writers, shapes, causes and counts, never a document's text.

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// zzLossLines is every loss line logs holds, each as level, path, writer, shape, cause and block,
// sorted. A block is named by the order in which its id first appears in the log (b0, b1, ...),
// since each service mints fresh ids: two runs attribute alike where the same blocks, in the same
// order, carry the same losses.
func zzLossLines(logs *storetest.LockedLog) []string {
	var lines []string
	blocks := map[string]string{}
	for _, line := range strings.Split(logs.String(), "\n") {
		if !strings.Contains(line, "writer=") || !strings.Contains(line, "shape=") {
			continue
		}
		id := lossField(line, "block")
		block, named := blocks[id]
		if !named {
			block = fmt.Sprintf("b%d", len(blocks))
			blocks[id] = block
		}
		lines = append(lines, fmt.Sprintf("level=%s path=%s writer=%s shape=%s cause=%s block=%s", lossField(line, "level"), lossField(line, "path"), lossField(line, "writer"), lossField(line, "shape"), lossField(line, "cause"), block))
	}
	slices.Sort(lines)
	return lines
}

func zzPrint(kind, id string, lines []string) {
	fmt.Printf("ZZLOSSLINES %s %s n=%d %s\n", kind, id, len(lines), strings.Join(lines, " | "))
}

// zzWrites writes a fresh copy of tree into a room as a browser does and then, each on a service of
// its own, settles the room, takes a snapshot of it and names a version of it, printing the loss
// lines each write logs under name. It returns the settlement's lines.
func zzWrites(t *testing.T, name string, tree func(*testing.T) *pmdoc.Node) []string {
	alice := model.Actor{Kind: "user", ID: "alice"}
	var settled []string
	t.Run(name+"/settlement", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", tree(t))
		settleBrowserWrite(t, service, artifactID)
		settled = zzLossLines(logs)
		zzPrint("settlement", name, settled)
	})
	for _, version := range []struct {
		path  string
		write func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"snapshot", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}},
		{"named-version", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named.", alice)
			return err
		}},
	} {
		t.Run(name+"/"+version.path, func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", tree(t))
			err := joinedWrite(service, func(ctx context.Context) error { return version.write(ctx, service, artifactID) })
			zzPrint(version.path, name, append(zzLossLines(logs), fmt.Sprintf("err=%v", err != nil)))
		})
	}
	return settled
}

// TestZZLossLines writes each tree of the generated goldens (ZZ_GOLDENS, pmdoc's testdata/basebytes)
// into a room and settles it, and seeds and settles each export version ZZ_LOSSY names (ids, one
// per line) from ZZ_EXPORT, printing the loss lines each write logs. It fails where a requested
// input is not read: no golden file, a golden that does not decode, an id the export does not
// hold, a version whose rendering does not parse, a read error, or a lossy room that logs no loss.
func TestZZLossLines(t *testing.T) {
	if dir := os.Getenv("ZZ_GOLDENS"); dir != "" {
		files, err := filepath.Glob(filepath.Join(dir, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatalf("no golden file in %s", dir)
		}
		slices.Sort(files)
		attempted, decoded, skipped := 0, 0, 0
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var goldens []struct {
				Name string          `json:"name"`
				Tree json.RawMessage `json:"tree"`
			}
			if err := json.Unmarshal(raw, &goldens); err != nil {
				t.Fatal(err)
			}
			for _, golden := range goldens {
				attempted++
				if _, err := pmdoc.ZZFromJSON(golden.Tree); err != nil {
					skipped++
					fmt.Printf("ZZSKIP %s %v\n", golden.Name, err)
					continue
				}
				decoded++
				zzWrites(t, filepath.Base(file)+"/"+golden.Name, func(t *testing.T) *pmdoc.Node {
					tree, err := pmdoc.ZZFromJSON(golden.Tree)
					if err != nil {
						t.Fatal(err)
					}
					pmdoc.EnsureBlockIDs(tree)
					return tree
				})
			}
		}
		fmt.Printf("ZZGOLDENS files=%d attempted=%d decoded=%d skipped=%d\n", len(files), attempted, decoded, skipped)
		if skipped > 0 || decoded == 0 {
			t.Errorf("goldens: %d attempted, %d decoded, %d skipped", attempted, decoded, skipped)
		}
	}
	ids := map[string]bool{}
	if path := os.Getenv("ZZ_LOSSY"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range strings.Fields(string(raw)) {
			ids[id] = false
		}
	}
	if len(ids) == 0 {
		return
	}
	file, err := os.Open(os.Getenv("ZZ_EXPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	alice := model.Actor{Kind: "user", ID: "alice"}
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		if found, wanted := ids[record.ID]; !wanted || found {
			continue
		}
		ids[record.ID] = true
		t.Run(record.ID, func(t *testing.T) {
			// The version seeded, as an upload writes it.
			service, artifactID, logs := roundTripService(t)
			err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SeedText(ctx, artifactID, record.MD, alice)
				return err
			})
			zzPrint("seed", record.ID, append(zzLossLines(logs), fmt.Sprintf("err=%v", err != nil)))
			// The version as a room holds it, written by a browser, then settled, snapshotted and
			// named.
			if _, err := pmdoc.ParseRendering(record.MD); err != nil {
				t.Fatalf("%s: its rendering does not parse: %v", record.ID, err)
			}
			lines := zzWrites(t, record.ID, func(t *testing.T) *pmdoc.Node {
				read, err := pmdoc.ParseRendering(record.MD)
				if err != nil {
					t.Fatal(err)
				}
				pmdoc.EnsureBlockIDs(read)
				return read
			})
			if len(lines) == 0 {
				t.Errorf("%s: the lossy room's settlement logged no loss", record.ID)
			}
		})
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	for id, found := range ids {
		if !found {
			t.Errorf("the export holds no version %s", id)
		}
	}
}
