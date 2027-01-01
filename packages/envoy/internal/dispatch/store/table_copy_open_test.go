package store

import (
	"slices"
	"testing"
)

func TestAnOpenItemOfATableCopyIsReadByItsReasonAndClosedOnlyUnderIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "start two copies", `insert into table_copies (copy) values ('probe'), ('other')`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ask := OpenTableCopyItem{Kind: "ask", ID: "2", Detail: "42703"}
	comment := OpenTableCopyItem{Kind: "comment", ID: "1", Detail: "no index"}
	later := OpenTableCopyItem{Kind: "comment", ID: "3", Detail: "body"}
	mark := func(copied, why string, item OpenTableCopyItem) {
		t.Helper()
		if err := MarkTableCopyOpen(ctx, tx, copied, why, []OpenTableCopyItem{item}); err != nil {
			t.Fatal(err)
		}
	}
	mark("probe", TableCopyDiffers, later)
	mark("probe", TableCopyToBuild, comment)
	mark("probe", TableCopyFailed, ask)
	mark("other", TableCopyDiffers, later)

	every, again := []string{TableCopyFailed, TableCopyToBuild, TableCopyDiffers}, []string{TableCopyFailed, TableCopyToBuild}
	var start OpenTableCopyItem
	expect := func(what string, whys []string, after OpenTableCopyItem, limit int, want ...OpenTableCopyItem) {
		t.Helper()
		items, err := ReadTableCopyOpen(ctx, tx, "probe", whys, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(items, want) {
			t.Errorf("%s: %+v, want %+v", what, items, want)
		}
	}
	expect("the copy's items of every reason", every, start, 10, ask, comment, later)
	expect("the items that the job does again", again, start, 10, ask, comment)
	expect("the first page", every, start, 2, ask, comment)
	expect("the page behind it", every, comment, 2, later)

	mark("probe", TableCopyDiffers, OpenTableCopyItem{Kind: "ask", ID: "2", Detail: "body"})
	later.Detail = "body, at"
	mark("probe", TableCopyDiffers, later)
	expect("the items that the job does again, once the comparison found one of them different", again, start, 10, ask, comment)
	expect("the different item, with the detail of the newer comparison", []string{TableCopyDiffers}, start, 10, later)

	for _, closed := range []struct {
		why  string
		item OpenTableCopyItem
	}{{TableCopyDiffers, ask}, {TableCopyDiffers, later}} {
		if err := CloseTableCopyOpen(ctx, tx, "probe", closed.why, closed.item); err != nil {
			t.Fatal(err)
		}
	}
	expect("the items left after one went and one stayed, since it stands for another reason", every, start, 10, ask, comment)
	if items, err := ReadTableCopyOpen(ctx, tx, "other", every, start, 10); err != nil || len(items) != 1 {
		t.Errorf("the other copy has the open items %+v (%v), want its one", items, err)
	}
}
