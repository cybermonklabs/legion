package keyset_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const path = "/api/v2/things"

func open(t *testing.T, order keyset.Order, address string, limit int) keyset.Page {
	t.Helper()
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	page, err := keyset.Open(order, target.EscapedPath(), target.Query(), limit)
	if err != nil {
		t.Fatalf("open %s: %v", address, err)
	}
	return page
}

type thing struct {
	id    string
	place keyset.Place
}

func placeOf(row thing) keyset.Place { return row.place }

func ids(rows []thing) []string {
	read := make([]string, len(rows))
	for index, row := range rows {
		read[index] = row.id
	}
	return read
}

func read(t *testing.T, database *store.Store, order keyset.Order, page keyset.Page) []thing {
	t.Helper()
	statement, arguments := "select id::text, "+order.Place()+" from things", []any{page.Fetch()}
	if page.After != nil {
		statement += " where " + order.After(2)
		arguments = append(arguments, order.Arguments(page.After)...)
	}
	statement += " order by " + order.Terms() + " limit $1"
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	defer rows.Close()
	var things []thing
	for rows.Next() {
		var row thing
		var values []*string
		if err := rows.Scan(&row.id, &values); err != nil {
			t.Fatal(err)
		}
		if row.place, err = order.ReadPlace(values); err != nil {
			t.Fatal(err)
		}
		things = append(things, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return things
}

func walk(t *testing.T, order keyset.Order, limit int, page func(keyset.Page) ([]thing, *string)) []string {
	t.Helper()
	var all []string
	for address, pages := path, 0; ; pages++ {
		if pages > 200 {
			t.Fatalf("the order %+v at limit %d has no last page", order, limit)
		}
		rows, next := page(open(t, order, address, limit))
		if len(rows) > limit {
			t.Fatalf("a page of %d rows at limit %d", len(rows), limit)
		}
		all = append(all, ids(rows)...)
		if next == nil {
			return all
		}
		if address = *next; len(rows) != limit {
			t.Fatalf("a page of %d rows at limit %d names a next page", len(rows), limit)
		}
	}
}

func seed(t *testing.T) (*store.Store, int) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `create table things (
		id uuid primary key,
		words text not null, words_or_none text,
		number integer not null, number_or_none integer,
		at timestamptz not null, at_or_none timestamptz,
		other uuid not null, other_or_none uuid
	)`); err != nil {
		t.Fatal(err)
	}
	words := []string{"CC-10", "CC-2", "a", "Z", "", "é", "CC-10"}
	start := time.Date(2026, 12, 31, 23, 59, 59, 999_998_000, time.UTC)
	const count = 14
	for index := range count {
		number, other := index%3-1, uuid.UUID{15: byte(index % 3)}
		at := start.Add(time.Duration(index%4) * time.Microsecond)
		arguments := []any{uuid.UUID{0: byte(index * 37), 15: 1}, words[index%len(words)], nil, number, nil, at, nil, other, nil}
		if index%3 != 0 {
			arguments[2], arguments[4], arguments[6], arguments[8] = arguments[1], arguments[3], arguments[5], arguments[7]
		}
		if _, err := database.Pool.Exec(context.Background(), `insert into things values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, arguments...); err != nil {
			t.Fatal(err)
		}
	}
	return database, count
}

func columns() []keyset.Column {
	var all []keyset.Column
	for _, kind := range []struct {
		name string
		kind keyset.Type
	}{{"words", keyset.Text}, {"number", keyset.Integer}, {"at", keyset.Time}, {"other", keyset.UUID}} {
		for _, descending := range []bool{false, true} {
			all = append(all,
				keyset.Column{SQL: kind.name, Type: kind.kind, Descending: descending},
				keyset.Column{SQL: kind.name + "_or_none", Type: kind.kind, Descending: descending, Empty: keyset.EmptyFirst},
				keyset.Column{SQL: kind.name + "_or_none", Type: kind.kind, Descending: descending, Empty: keyset.EmptyLast},
				keyset.Column{SQL: kind.name + "_or_none", Type: kind.kind, Descending: descending, Empty: keyset.EmptyAlwaysLast},
			)
		}
	}
	return all
}

func orders() []keyset.Order {
	all := columns()
	forms := len(all) / 4
	var orders []keyset.Order
	for _, descending := range []bool{false, true} {
		id := keyset.Column{SQL: "id", Type: keyset.UUID, Descending: descending}
		for _, column := range all {
			orders = append(orders, keyset.Order{Name: "one", Columns: []keyset.Column{column, id}})
		}
		for first := range forms {
			for second := range forms {
				kind := second % 4
				orders = append(orders, keyset.Order{Name: "two", Columns: []keyset.Column{all[kind*forms+first], all[(kind+1)%4*forms+second], id}})
			}
		}
	}
	return orders
}

func TestThePagesOfEveryOrderHoldTheWholeListOnce(t *testing.T) {
	t.Parallel()
	database, count := seed(t)
	for _, order := range orders() {
		if err := order.Check(); err != nil {
			t.Fatal(err)
		}
		whole := read(t, database, order, open(t, order, path, 100))
		if len(whole) != count {
			t.Fatalf("the order %+v reads %d rows, want %d", order, len(whole), count)
		}
		for index := 1; index < len(whole); index++ {
			if order.Compare(whole[index-1].place, whole[index].place) >= 0 || order.Compare(whole[index].place, whole[index-1].place) <= 0 {
				t.Fatalf("the order %+v: the database reads %s before %s, and Compare does not", order, whole[index-1].id, whole[index].id)
			}
		}
		if !slices.ContainsFunc(order.Columns, func(column keyset.Column) bool { return column.Empty == keyset.EmptyAlwaysLast }) {
			backwards := ids(read(t, database, order.Reversed(), open(t, order.Reversed(), path, 100)))
			slices.Reverse(backwards)
			if !slices.Equal(backwards, ids(whole)) {
				t.Errorf("the order %+v read backwards is %v, want %v", order, backwards, ids(whole))
			}
		}
		for _, limit := range []int{1, 3} {
			paged := walk(t, order, limit, func(page keyset.Page) ([]thing, *string) {
				return keyset.Cut(page, read(t, database, order, page), placeOf)
			})
			if !slices.Equal(paged, ids(whole)) {
				t.Errorf("the order %+v at limit %d: %v, want %v", order, limit, paged, ids(whole))
			}
			sorted := walk(t, order, limit, func(page keyset.Page) ([]thing, *string) {
				rows := slices.Clone(whole)
				slices.Reverse(rows)
				return keyset.Sort(page, rows, placeOf)
			})
			if !slices.Equal(sorted, ids(whole)) {
				t.Errorf("Go reads the order %+v at limit %d as %v, want %v", order, limit, sorted, ids(whole))
			}
		}
	}
}

func TestTheRowsWithoutAValueCanStayLastInTheOrderReadBackwards(t *testing.T) {
	t.Parallel()
	database, count := seed(t)
	order := keyset.Order{Name: "last", Columns: []keyset.Column{
		{SQL: "number_or_none", Type: keyset.Integer, Empty: keyset.EmptyAlwaysLast}, {SQL: "id", Type: keyset.UUID},
	}}
	parts := func(order keyset.Order) ([]string, []string) {
		t.Helper()
		rows := read(t, database, order, open(t, order, path, 100))
		without := slices.IndexFunc(rows, func(row thing) bool { return row.place[0] == keyset.Value{} })
		if len(rows) != count || without < 2 || len(rows)-without < 2 {
			t.Fatalf("the order %+v reads %d rows, and the first without a number is at %d", order, len(rows), without)
		}
		if slices.ContainsFunc(rows[without:], func(row thing) bool { return row.place[0] != keyset.Value{} }) {
			t.Errorf("the order %+v reads a row with a number behind one without", order)
		}
		return ids(rows[:without]), ids(rows[without:])
	}
	held, empty := parts(order)
	heldBackwards, emptyBackwards := parts(order.Reversed())
	slices.Reverse(heldBackwards)
	slices.Reverse(emptyBackwards)
	if !slices.Equal(heldBackwards, held) || !slices.Equal(emptyBackwards, empty) {
		t.Errorf("read backwards, the rows with a number are %v and those without %v, want %v and %v", heldBackwards, emptyBackwards, held, empty)
	}
}

func TestARowThatStaysComesOnceWhileOthersJoinAndLeave(t *testing.T) {
	t.Parallel()
	database, count := seed(t)
	order := keyset.Order{Name: "at", Fixed: true, Columns: []keyset.Column{
		{SQL: "at", Type: keyset.Time, Descending: true}, {SQL: "id", Type: keyset.UUID, Descending: true},
	}}
	change := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), statement, arguments...); err != nil {
			t.Fatal(err)
		}
	}
	stayed := ids(read(t, database, order, open(t, order, path, 100)))
	step := 0
	paged := walk(t, order, 1, func(page keyset.Page) ([]thing, *string) {
		rows, next := keyset.Cut(page, read(t, database, order, page), placeOf)
		step++
		if step%4 == 0 {
			change(`delete from things where id = $1`, rows[0].id)
		}
		if step%5 == 0 {
			change(`insert into things select $1, words, null, number, null, at + interval '1 second', null, other, null from things limit 1`, uuid.New())
		}
		change(`update things set number = -number, words = words || 'x'`)
		return rows, next
	})
	if !slices.Equal(paged, stayed) || len(paged) != count {
		t.Errorf("the pages hold %v, want %v", paged, stayed)
	}
}

func TestALatePageReadsItsOwnRowsOfTheIndexAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const count, limit = 20_000, 50
	if _, err := database.Pool.Exec(context.Background(), `create table things as
		select gen_random_uuid() as id, 'P' as project, timestamptz '2026-01-01' + number / 10 * interval '1 second' as at
		from generate_series(1, $1::integer) number`, count); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`create index things_at on things (project, at desc, id desc)`, `create index things_mixed on things (project, at desc, id)`, `vacuum analyze things`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, descending := range []bool{true, false} {
		order := keyset.Order{Name: "at", Fixed: true, Columns: []keyset.Column{
			{SQL: "at", Type: keyset.Time, Descending: true}, {SQL: "id", Type: keyset.UUID, Descending: descending},
		}}
		late := keyset.Place{keyset.IntegerValue(time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC).UnixMicro()), keyset.UUIDValue(uuid.Max)}
		if !descending {
			late[1] = keyset.UUIDValue(uuid.Nil)
		}
		var plan []byte
		if err := database.Pool.QueryRow(context.Background(), `explain (analyze, format json) select id from things where project = 'P' and `+
			order.After(2)+` order by `+order.Terms()+` limit $1`, append([]any{limit}, order.Arguments(late)...)...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		type node struct {
			Type    string  `json:"Node Type"`
			Rows    float64 `json:"Actual Rows"`
			Removed float64 `json:"Rows Removed by Filter"`
			Below   []node  `json:"Plans"`
		}
		var answer []struct{ Plan node }
		if err := json.Unmarshal(plan, &answer); err != nil {
			t.Fatal(err)
		}
		scan := answer[0].Plan
		for len(scan.Below) > 0 {
			scan = scan.Below[0]
		}
		if !strings.HasPrefix(scan.Type, "Index") || scan.Rows != limit || scan.Removed > 10 {
			t.Errorf("a late page of an order by time and id (id descending %t) reads more than its %d rows:\n%s", descending, limit, plan)
		}
	}
}

func TestTheNextPageKeepsTheQueryAndTakesAnotherLimit(t *testing.T) {
	t.Parallel()
	order := keyset.Order{Name: "number", Fixed: true, Columns: []keyset.Column{{Type: keyset.Integer}}}
	rows := []int64{5, 1, 4, 2, 3}
	place := func(number int64) keyset.Place { return keyset.Place{keyset.IntegerValue(number)} }
	address := "/api/v2/projects/A%2FB/things?q=two+words&limit=2&label=b&label=a&offset=4"
	first, next := keyset.Sort(open(t, order, address, 2), slices.Clone(rows), place)
	if !slices.Equal(first, []int64{1, 2}) || next == nil {
		t.Fatalf("the first page is %v, next %v", first, next)
	}
	kept, token, _ := strings.Cut(*next, "&page_token=")
	if want := "/api/v2/projects/A%2FB/things?label=b&label=a&limit=2&q=two+words"; kept != want || token == "" {
		t.Errorf("the next page is %s, want %s and a page_token", *next, want)
	}
	rest, next := keyset.Sort(open(t, order, strings.Replace(*next, "limit=2", "limit=3", 1), 3), slices.Clone(rows), place)
	if !slices.Equal(rest, []int64{3, 4, 5}) || next != nil {
		t.Errorf("the next page at another limit is %v, next %v, want the other three and no next page", rest, next)
	}
	if none, next := keyset.Sort(open(t, order, address, 0), slices.Clone(rows), place); len(none) != 0 || next != nil {
		t.Errorf("limit=0 answers %v, next %v", none, next)
	}
	behind := open(t, order, path, 2)
	for offset, want := range map[int][]int64{2: {3, 4}, 3: {4, 5}, 4: {5}, 9: {}} {
		behind.Offset = offset
		if got, next := keyset.Sort(behind, slices.Clone(rows), place); !slices.Equal(got, want) || (next != nil) != (offset == 2) {
			t.Errorf("the page behind the first %d rows is %v, next %v, want %v", offset, got, next, want)
		}
	}
}

func TestAPageWithNoRowsIsEmptyAndNotNil(t *testing.T) {
	t.Parallel()
	order := keyset.Order{Name: "number", Fixed: true, Columns: []keyset.Column{{Type: keyset.Integer}}}
	for name, read := range map[string]func(keyset.Page, []thing, func(thing) keyset.Place) ([]thing, *string){"Cut": keyset.Cut[thing], "Sort": keyset.Sort[thing]} {
		for _, limit := range []int{0, 2} {
			if rows, next := read(open(t, order, path, limit), nil, placeOf); rows == nil || len(rows) != 0 || next != nil {
				t.Errorf("%s of no rows at limit %d answers %#v, next %v, want an empty page and no next one", name, limit, rows, next)
			}
		}
	}
}

func TestATokenIsTakenOnlyForTheListAndTheQueryThatMadeIt(t *testing.T) {
	t.Parallel()
	order := keyset.Order{Name: "words", Columns: []keyset.Column{
		{Type: keyset.Text}, {Type: keyset.Time, Descending: true, Empty: keyset.EmptyLast}, {Type: keyset.Integer}, {Type: keyset.UUID},
	}}
	place := keyset.Place{keyset.TextValue("CC-10 é"), {}, keyset.IntegerValue(-7), keyset.UUIDValue(uuid.UUID{15: 9})}
	rows := []keyset.Place{place, place}
	_, next := keyset.Cut(open(t, order, path+"?q=a&sort=words", 1), rows, func(row keyset.Place) keyset.Place { return row })
	if next == nil {
		t.Fatal("the first page names no next one")
	}
	if got := open(t, order, *next, 1).After; !slices.Equal(got, place) {
		t.Fatalf("the token holds %+v, want %+v", got, place)
	}
	target, err := url.Parse(*next)
	if err != nil {
		t.Fatal(err)
	}
	refusal := func(order keyset.Order, path string, change func(url.Values)) error {
		query := target.Query()
		change(query)
		_, err := keyset.Open(order, path, query, 1)
		return err
	}
	same := func(url.Values) {}
	byNumber, backwards := order, order.Reversed()
	byNumber.Columns = slices.Clone(order.Columns)
	byNumber.Columns[3].Type = keyset.Text
	for name, test := range map[string]struct{ got, want error }{
		"another limit":               {refusal(order, path, func(query url.Values) { query.Set("limit", "9") }), nil},
		"another filter":              {refusal(order, path, func(query url.Values) { query.Set("q", "b") }), keyset.ErrFilters},
		"one filter more":             {refusal(order, path, func(query url.Values) { query.Set("as_of", "2026-01-01T00:00:00Z") }), keyset.ErrFilters},
		"the order backwards":         {refusal(backwards, path, same), keyset.ErrFilters},
		"a column of another type":    {refusal(byNumber, path, same), keyset.ErrFilters},
		"another list":                {refusal(order, path+"/more", same), keyset.ErrToken},
		"an empty token":              {refusal(order, path, func(query url.Values) { query.Set("page_token", "") }), keyset.ErrToken},
		"a token that is no base64":   {refusal(order, path, func(query url.Values) { query.Set("page_token", "a+b/") }), keyset.ErrToken},
		"a token with more behind it": {refusal(order, path, func(query url.Values) { query.Set("page_token", query.Get("page_token")+"AAAA") }), keyset.ErrToken},
	} {
		if !errors.Is(test.got, test.want) || test.want == nil && test.got != nil {
			t.Errorf("%s: %v, want %v", name, test.got, test.want)
		}
	}
	text := target.Query().Get("page_token")
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	for size := range len(raw) {
		cut := base64.RawURLEncoding.EncodeToString(raw[:size])
		if err := refusal(order, path, func(query url.Values) { query.Set("page_token", cut) }); !errors.Is(err, keyset.ErrToken) {
			t.Errorf("the first %d bytes of a token: %v, want %v", size, err, keyset.ErrToken)
		}
	}
	for at := range raw {
		for bit := range 8 {
			changed := slices.Clone(raw)
			changed[at] ^= 1 << bit
			sent := base64.RawURLEncoding.EncodeToString(changed)
			query := target.Query()
			query.Set("page_token", sent)
			page, err := keyset.Open(order, path, query, 1)
			if err != nil {
				continue
			}
			_, next := keyset.Cut(page, []keyset.Place{page.After, page.After}, func(row keyset.Place) keyset.Place { return row })
			if !strings.HasSuffix(*next, "page_token="+sent) {
				t.Errorf("a token with bit %d of byte %d changed is read as a place that another token names", bit, at)
			}
		}
	}
}

func TestATokenThatTheDatabaseCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		kind  keyset.Type
		value keyset.Value
	}{
		"a zero byte":                 {keyset.Text, keyset.TextValue("a\x00b")},
		"text that is no UTF-8":       {keyset.Text, keyset.TextValue("a\xff")},
		"a time before the first one": {keyset.Time, keyset.IntegerValue(time.Date(-4713, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro())},
	} {
		order := keyset.Order{Name: "value", Columns: []keyset.Column{{Type: test.kind}}}
		_, next := keyset.Cut(open(t, order, path, 1), []keyset.Value{test.value, test.value}, func(value keyset.Value) keyset.Place { return keyset.Place{value} })
		target, err := url.Parse(*next)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := keyset.Open(order, path, target.Query(), 1); !errors.Is(err, keyset.ErrToken) {
			t.Errorf("%s: %v, want %v", name, err, keyset.ErrToken)
		}
	}
}

func TestAnOrderThatCannotBePagedIsNamed(t *testing.T) {
	t.Parallel()
	id := keyset.Column{SQL: "id", Type: keyset.UUID}
	maybe := id
	maybe.Empty = keyset.EmptyLast
	for name, order := range map[string]keyset.Order{
		"no name":         {Columns: []keyset.Column{id}},
		"no column":       {Name: "id"},
		"no unique place": {Name: "id", Columns: []keyset.Column{id, maybe}},
	} {
		if order.Check() == nil {
			t.Errorf("%s: Check finds nothing", name)
		}
	}
	order := keyset.Order{Name: "id", Columns: []keyset.Column{id}}
	if _, err := order.ReadPlace([]*string{nil}); err == nil {
		t.Error("ReadPlace takes a row without the value that each row has")
	}
	if _, err := order.ReadPlace(nil); err == nil {
		t.Error("ReadPlace takes a row without a place")
	}
	text := "no uuid"
	if _, err := order.ReadPlace([]*string{&text}); err == nil {
		t.Errorf("ReadPlace takes %q for a uuid", text)
	}
}
