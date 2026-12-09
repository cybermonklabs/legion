package api

import (
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The fixed fixture uses all-MiniLM-L6-v2 revision 1110a243fdf4706b3f48f1d95db1a4f5529b4d41,
// encoding this repository's own tracked Markdown files and Go comments at commit
// 7cbf71f720ccb30ca6eb6f7dd2c9f447fe746c53 in 1200-character pieces with 200 overlap, and no
// other text. It takes 2400 corpus vectors and 100 held-out queries from the first 20,500
// distinct pieces in sha256 order. testdata/make_meaning_recall.py regenerates it.
// Native 384-dimensional values are stored as float16 to keep the fixture below 2 MiB.
// That storage slightly perturbs the original values; fourfold expansion then preserves the
// decoded vectors' cosine and Hamming order at the database's 1536 dimensions.
// No model or network call runs in this test.
//
// The candidates run over each binary graph's copy of the fixture, the comment windows' and the
// document windows', as a window arm runs them (searchMeaningBinaryCandidates): a walk of
// store.MeaningGraphPool windows, rescored by exact cosine, of which the arm keeps its window
// depth, searchWindowCandidates, measured as recall@100, the items a kind's arm ranks, under the
// settings a statement over the binary graphs runs with (searchMeaningScans[meaningWalkBinary]). The floor is set on
// this fixture, which holds 2400 windows of a kind: in four builds of each kind's graph a pool of
// 2,000 measured 1.0000 and a pool of 200 0.8278 to 0.8299, and in three of them a pool of 1,000
// measured 0.9986 to 0.9989 and a pool of 400 0.9541 to 0.9555. So 0.995 fails any pool of 400
// windows or fewer. On so small a corpus a pool of 1,000 already meets the floor; the recall a
// pool of 2,000 holds at production's size is store.MeaningGraphPool's measurement. The shape
// runs with its pool cut to 200 and to 20 windows as controls, each of which must fall below the
// floor the real pool must meet.
func TestMeaningRecallOnFixedRealModelVectors(t *testing.T) {
	t.Parallel()
	const floor, k = 0.995, 100
	database := storetest.Open(t)
	corpus, queries := realMeaningFixture(t)
	ids, literals := make([]string, len(corpus)), make([]string, len(corpus))
	for i, v := range corpus {
		ids[i] = fmt.Sprint(i)
		literals[i] = embed.Literal(v)
	}
	kinds := []string{"document_block", "comment_block"}
	for _, kind := range kinds {
		if _, err := database.Pool.Exec(t.Context(), `insert into embeddings(kind,id,text_snapshot,content_hash,model,embedding)
   select $1,id,'fixture','fixture','real-model',v::vector from unnest($2::text[],$3::text[]) x(id,v)`, kind, ids, literals); err != nil {
			t.Fatal(err)
		}
	}
	settings := append(searchScanSettings(searchMeaningScans[meaningWalkBinary], searchStatementBound), searchPlanSettings...)
	for _, kind := range kinds {
		candidates := func(pool int) string { return binaryCandidatesOf(kind, "real-model", pool, searchWindowCandidates) }
		type recallSide struct {
			name string
			sql  string
			hits int
		}
		sides := []recallSide{{name: "pool " + strconv.Itoa(store.MeaningGraphPool), sql: candidates(store.MeaningGraphPool)}}
		for _, cut := range []int{200, 20} {
			sides = append(sides, recallSide{name: "pool " + strconv.Itoa(cut) + " control", sql: candidates(cut)})
		}
		for qi, q := range queries {
			literal := embed.Literal(q)
			exactIDs := exactCosineOrder(t, database, kind, "real-model", literal, k)
			if len(exactIDs) != k {
				t.Fatalf("the exact oracle enumerated %d rows, want %d", len(exactIDs), k)
			}
			exact := map[string]bool{}
			for _, id := range exactIDs {
				exact[id] = true
			}
			for at := range sides {
				side := &sides[at]
				count := 0
				runSearchStatement(t, t.Context(), database, side.sql, []any{literal}, settings, func(row pgx.CollectableRow) error {
					var id string
					if err := row.Scan(&id); err != nil {
						return err
					}
					if count < k && exact[id] {
						side.hits++
					}
					count++
					return nil
				})
				if at == 0 && count != searchWindowCandidates {
					t.Fatalf("%s query %d returned %d windows, want %d", kind, qi, count, searchWindowCandidates)
				}
			}
			if qi == 0 {
				read, raw := readBinaryWalk(t, database, sides[0].sql, literal, settings,
					searchMeaningArmIndexes[strings.TrimSuffix(kind, "_block")], store.MeaningGraphPool)
				if !read.full || !read.walked || !read.rescored || read.fallback {
					t.Fatalf("the real-vector probe did not run a full binary walk of %d windows and its rescore alone: %+v\n%s", store.MeaningGraphPool, read, raw)
				}
			}
		}
		measured := make([]string, 0, len(sides))
		for at, side := range sides {
			recall := float64(side.hits) / float64(k*len(queries))
			measured = append(measured, fmt.Sprintf("%s %.4f", side.name, recall))
			switch {
			case at == 0 && recall < floor:
				t.Errorf("%s: recall@%d %.4f < %.4f", kind, k, recall, floor)
			case at > 0 && recall >= floor:
				t.Errorf("%s: the %s passed the floor: recall@%d %.4f >= %.4f", kind, side.name, k, recall, floor)
			}
		}
		t.Logf("%s recall@%d: %s; floor %.3f", kind, k, strings.Join(measured, ", "), floor)
	}
}

// realMeaningFixture is the fixture's corpus and its held-out queries, decoded and expanded to
// embed.Dimension.
func realMeaningFixture(t *testing.T) ([][]float32, [][]float32) {
	t.Helper()
	f, err := os.Open("testdata/meaning_recall.f16.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var header struct {
		Magic                       [4]byte
		Dimensions, Corpus, Queries uint32
	}
	if err := binary.Read(gz, binary.LittleEndian, &header); err != nil {
		t.Fatal(err)
	}
	if string(header.Magic[:]) != "MQV1" || header.Dimensions != 384 || header.Corpus != 2400 || header.Queries != 100 {
		t.Fatalf("unexpected fixture header %+v", header)
	}
	vectors := make([][]float32, int(header.Corpus+header.Queries))
	packed := make([]uint16, header.Dimensions)
	for i := range vectors {
		if err := binary.Read(gz, binary.LittleEndian, packed); err != nil {
			t.Fatal(err)
		}
		v := make([]float32, embed.Dimension)
		for j, bits := range packed {
			exponent, mantissa := int((bits>>10)&31), int(bits&1023)
			if exponent == 31 {
				t.Fatal("non-finite fixture value")
			}
			var value float32
			if exponent == 0 {
				value = float32(math.Ldexp(float64(mantissa), -24))
			} else {
				value = float32(math.Ldexp(float64(mantissa+1024), exponent-25))
			}
			if bits&0x8000 != 0 {
				value = -value
			}
			for part := range 4 {
				v[part*int(header.Dimensions)+j] = value / 2
			}
		}
		vectors[i] = v
	}
	return vectors[:header.Corpus], vectors[header.Corpus:]
}
