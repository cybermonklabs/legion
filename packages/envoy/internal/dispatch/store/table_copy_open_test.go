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

	ask := OpenTableCopyItem{Kind: "ask", ID: "2", Why: TableCopyFailed, Detail: "42703"}
	comment := OpenTableCopyItem{Kind: "comment", ID: "1", Why: TableCopyToBuild, Detail: "no index"}
	later := OpenTableCopyItem{Kind: "comment", ID: "3", Why: TableCopyDiffers, Detail: "body"}
	mark := func(copied string, items ...OpenTableCopyItem) {
		t.Helper()
		if err := MarkTableCopyOpen(ctx, tx, copied, items); err != nil {
			t.Fatal(err)
		}
	}
	mark("probe", later, comment, ask)
	mark("other", later)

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

	mark("probe", OpenTableCopyItem{Kind: "ask", ID: "2", Why: TableCopyDiffers, Detail: "body"})
	later.Detail = "body, at"
	mark("probe", later)
	mark("probe", OpenTableCopyItem{Kind: "comment", ID: "3", Why: TableCopyFailed, Detail: "42703"})
	expect("the items that the job does again, once the comparison found one of them different", again, start, 10, ask, comment)
	expect("the different item, with the detail of the newer comparison, once a save failed on it too", []string{TableCopyDiffers}, start, 10, later)

	comment.Why, comment.Detail = TableCopyFailed, "23514"
	mark("probe", comment)
	expect("an item to build, once a copy of it failed", again, start, 10, ask, comment)
	mark("probe", OpenTableCopyItem{Kind: "comment", ID: "1", Why: TableCopyToBuild, Detail: "locked"})
	expect("a failed item that the fill leaves for later", again, start, 10, ask, comment)

	differs := ask
	differs.Why = TableCopyDiffers
	for _, closed := range []OpenTableCopyItem{differs, later} {
		if err := CloseTableCopyOpen(ctx, tx, "probe", closed); err != nil {
			t.Fatal(err)
		}
	}
	expect("the items left after one went and one stayed, since it stands for another reason", every, start, 10, ask, comment)
	if items, err := ReadTableCopyOpen(ctx, tx, "other", every, start, 10); err != nil || len(items) != 1 {
		t.Errorf("the other copy has the open items %+v (%v), want its one", items, err)
	}
}
