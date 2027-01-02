//go:build !race && testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func speedText(size int) string {
	var text strings.Builder
	for n := 0; ; n++ {
		next := editedBlock(n, editedBlockBytes) + "\n\n"
		if text.Len()+len(next) > size {
			return strings.TrimRight(text.String(), "\n") + "\n"
		}
		text.WriteString(next)
	}
}

// TestSpeedWholeUploads times whole upload requests that change one word, beside the reading and
// writing of the same text, on a server with PostgreSQL.
//
//nolint:paralleltest // it times the whole process.
func TestSpeedWholeUploads(t *testing.T) {
	if servesEditPage(t) {
		return
	}
	if os.Getenv("SPEED_UPLOADS") == "" {
		t.Skip("SPEED_UPLOADS is not set")
	}
	for _, size := range []int{7 << 10, 68 << 10, 266 << 10, pmdoc.MaxDocumentBytes - 8192} {
		filled := editShape{
			name:     fmt.Sprintf("whole uploads %d", size),
			markdown: func(*testing.T) string { return speedText(size) },
			stored: func(t *testing.T, uploaded []byte) []byte {
				if size < 200<<10 {
					return uploaded
				}
				return grownState(t, uploaded, grownStateBytes)
			},
		}
		rig := newEditRig(t, storetest.OpenFilled(t, filledShape(t, filled)))
		warmUp(t, rig, rig.named(t, warmUpDocument))
		document := rig.measured(t, filled)
		stored := rig.stored(t, document)
		places := placesOf(t, stored).change
		markdown := markdownOf(t, treeOf(t, decodedState(t, stored)))
		var whole, reading []float64
		for number := range 60 {
			place := &places[number%len(places)]
			phrase := place.phrase
			words := strings.Fields(phrase)
			words[len(words)-2] = fmt.Sprintf("changed%d", number)
			if count := strings.Count(markdown, phrase); count != 1 {
				t.Fatalf("the phrase of place %d stands %d times in the text", number, count)
			}
			place.phrase = strings.Join(words, " ")
			next := strings.Replace(markdown, phrase, place.phrase, 1)
			body, kind, err := apitest.MultipartUpload(map[string]string{
				"name": measuredDocument, "precondition": apitest.UploadBaseField(t, rig.handler, document.id),
			}, measuredDocument, "text/markdown", []byte(next))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+document.issue+"/artifacts", body)
			request.Header.Set("Content-Type", kind)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			start := time.Now()
			rig.handler.ServeHTTP(response, request)
			took := time.Since(start)
			if response.Code != http.StatusCreated {
				t.Fatalf("upload: %d %.300s", response.Code, response.Body.String())
			}
			start = time.Now()
			tree, _, _, err := pmdoc.ParseWritten(next, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := pmdoc.RenderWithLayout(tree); err != nil {
				t.Fatal(err)
			}
			work := time.Since(start)
			markdown = next
			if number >= 10 {
				whole = append(whole, float64(took.Microseconds())/1000)
				reading = append(reading, float64(work.Microseconds())/1000)
			}
		}
		at := func(values []float64, p int) float64 {
			slices.Sort(values)
			return values[max((p*len(values)+99)/100, 1)-1]
		}
		fmt.Printf("WHOLE-UPLOAD bytes=%d n=%d request p50=%.1f p95=%.1f; reading and writing the text once p50=%.1f p95=%.1f\n",
			len(markdown), len(whole), at(whole, 50), at(whole, 95), at(reading, 50), at(reading, 95))
	}
}
