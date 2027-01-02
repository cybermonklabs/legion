package wholelist_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

type row struct {
	Key string `json:"key"`
}

type call struct {
	limit, offset int
}

type server struct {
	pages []wholelist.Page[row]
	calls []call
}

func (s *server) read(_ context.Context, limit, offset int) (wholelist.Page[row], error) {
	s.calls = append(s.calls, call{limit, offset})
	if len(s.pages) == 0 {
		return wholelist.Page[row]{}, fmt.Errorf("no page left for offset %d", offset)
	}
	page := s.pages[0]
	s.pages = s.pages[1:]
	return page, nil
}

func rows(from, to int) []row {
	out := make([]row, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, row{Key: fmt.Sprintf("r%03d", i)})
	}
	return out
}

func page(items []row, n int) wholelist.Page[row] {
	return wholelist.Page[row]{Items: items, Total: new(n)}
}

func key(r row) string { return r.Key }

func readAll(t *testing.T, s *server) ([]row, error) {
	t.Helper()
	return wholelist.Read(context.Background(), s.read, key, wholelist.KeptChanging)
}

func failureDetail(t *testing.T, err error) (string, string) {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) {
		t.Fatalf("error %v is not a *clikit.CommandError", err)
	}
	if failure.Exit != clikit.Failed {
		t.Fatalf("exit %d, want %d", failure.Exit, clikit.Failed)
	}
	return failure.Problem.Code, failure.Problem.Detail
}

func TestReadOnePageAsksTwoHundredFromZero(t *testing.T) {
	s := &server{pages: []wholelist.Page[row]{page(rows(0, 3), 3)}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, rows(0, 3)) {
		t.Fatalf("rows %v", got)
	}
	if want := []call{{200, 0}}; !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %v, want %v", s.calls, want)
	}
}

func TestReadEmptyListWithNullItems(t *testing.T) {
	s := &server{pages: []wholelist.Page[row]{{Items: nil, Total: new(0)}}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || len(s.calls) != 1 {
		t.Fatalf("rows %v calls %v", got, s.calls)
	}
}

func TestReadPagesOverlapByOneRow(t *testing.T) {
	all := rows(0, 450)
	s := &server{pages: []wholelist.Page[row]{
		page(all[0:200], 450),
		page(all[199:399], 450),
		page(all[398:450], 450),
	}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, all) {
		t.Fatalf("got %d rows, want 450 in order", len(got))
	}
	if want := []call{{200, 0}, {200, 199}, {200, 398}}; !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %v, want %v", s.calls, want)
	}
}

func TestReadFullLastPageReadsTheOverlapRowAgain(t *testing.T) {
	all := rows(0, 200)
	s := &server{pages: []wholelist.Page[row]{page(all, 200), page(all[199:], 200)}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, all) {
		t.Fatalf("got %d rows", len(got))
	}
	if want := []call{{200, 0}, {200, 199}}; !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %v, want %v", s.calls, want)
	}
}

func TestReadStartsAgainWhenTheTotalChanges(t *testing.T) {
	first := rows(0, 250)
	again := rows(0, 251)
	s := &server{pages: []wholelist.Page[row]{
		page(first[0:200], 250),
		page(again[199:251], 251),
		page(again[0:200], 251),
		page(again[199:251], 251),
	}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, again) {
		t.Fatalf("got %d rows", len(got))
	}
	if want := []call{{200, 0}, {200, 199}, {200, 0}, {200, 199}}; !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("calls %v, want %v", s.calls, want)
	}
}

func TestReadStartsAgainWhenTheOverlapRowMoved(t *testing.T) {
	all := rows(0, 250)
	shifted := append([]row{{Key: "new"}}, all[:249]...)
	s := &server{pages: []wholelist.Page[row]{
		page(all[0:200], 250),
		page(shifted[199:250], 250),
		page(all[0:200], 250),
		page(all[199:250], 250),
	}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, all) {
		t.Fatalf("got %d rows", len(got))
	}
	if len(s.calls) != 4 {
		t.Fatalf("calls %v", s.calls)
	}
}

func TestReadStartsAgainOnARepeatedKey(t *testing.T) {
	twice := []row{{Key: "a"}, {Key: "a"}}
	s := &server{pages: []wholelist.Page[row]{
		page(twice, 2),
		page([]row{{Key: "a"}, {Key: "b"}}, 2),
	}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if want := []row{{Key: "a"}, {Key: "b"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %v", got)
	}
}

func TestReadStartsAgainWhenAPageAddsNothing(t *testing.T) {
	all := rows(0, 300)
	s := &server{pages: []wholelist.Page[row]{
		page(all[0:200], 300),
		page(all[199:200], 300),
		page(all[0:200], 300),
		page(all[199:300], 300),
	}}
	got, err := readAll(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 300 || len(s.calls) != 4 {
		t.Fatalf("got %d rows in %d calls", len(got), len(s.calls))
	}
}

func TestReadStopsAfterThreeReadingsThatEachChanged(t *testing.T) {
	var pages []wholelist.Page[row]
	for range 3 {
		pages = append(pages, page(rows(0, 200), 250), page(rows(199, 251), 251))
	}
	s := &server{pages: pages}
	_, err := readAll(t, s)
	code, detail := failureDetail(t, err)
	if detail != "The list kept changing while it was read. Run the command again." {
		t.Fatalf("detail %q", detail)
	}
	if code == "" {
		t.Fatal("no code")
	}
	if len(s.calls) != 6 {
		t.Fatalf("calls %v, want 6", s.calls)
	}
}

func TestReadNamesTheChangedTextItIsGiven(t *testing.T) {
	var pages []wholelist.Page[row]
	for range 3 {
		pages = append(pages, page([]row{{Key: "a"}, {Key: "a"}}, 2))
	}
	s := &server{pages: pages}
	_, err := wholelist.Read(context.Background(), s.read, key, wholelist.Moved("/api/v2/issues/DSP-1/step-tasks"))
	_, detail := failureDetail(t, err)
	want := "The list /api/v2/issues/DSP-1/step-tasks changed during each of 3 readings, so this command did not read all of it. Run the command again."
	if detail != want {
		t.Fatalf("detail %q\nwant   %q", detail, want)
	}
}

func TestReadRefusesAPageWithNoTotal(t *testing.T) {
	s := &server{pages: []wholelist.Page[row]{{Items: rows(0, 1)}}}
	_, err := readAll(t, s)
	_, detail := failureDetail(t, err)
	if detail != "Dispatch returned an invalid list." {
		t.Fatalf("detail %q", detail)
	}
	if len(s.calls) != 1 {
		t.Fatalf("calls %v, want one read and no second reading", s.calls)
	}
}

func TestReadReturnsTheReadError(t *testing.T) {
	sent := errors.New("refused")
	read := func(context.Context, int, int) (wholelist.Page[row], error) { return wholelist.Page[row]{}, sent }
	_, err := wholelist.Read(context.Background(), read, key, wholelist.KeptChanging)
	if !errors.Is(err, sent) {
		t.Fatalf("error %v, want the read's own error", err)
	}
}
