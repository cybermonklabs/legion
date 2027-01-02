package keyset

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	limitKey  = "limit"
	offsetKey = "offset"
	tokenKey  = "page_token"
)

var (
	// ErrToken is Open's refusal of a page_token that is no token of the list.
	ErrToken = errors.New("keyset: the page token is no token of this list")
	// ErrFilters is Open's refusal of a page_token of the list that was read with other filters, in another
	// order or with other parts of each row.
	ErrFilters = errors.New("keyset: the page token was made with another query")
)

// Page is the page that a request asks for: at most Limit rows from behind the place After, or, where After
// is nil, from behind the first Offset rows.
type Page struct {
	Limit  int
	Offset int
	After  Place

	order Order
	path  string
	query url.Values
}

// Open reads which page of a list a request asks for. The path is the request's path as it was sent
// (URL.EscapedPath), and the query is its query as the decoder accepted it. A token is taken only for the
// path, the query without its limit, and the form of the order that made it: its name, and the type, the
// direction and the place of missing values of each column. So the place of an order whose form has changed
// since is refused and never read as a place of the new one. The SQL of a column is not part of the form: a
// column that reads another value under the same form needs another name for its order.
func Open(order Order, path string, query url.Values, limit int) (Page, error) {
	page := Page{Limit: limit, order: order, path: path, query: query}
	if !query.Has(tokenKey) {
		return page, nil
	}
	var err error
	page.After, err = page.readToken(query.Get(tokenKey))
	return page, err
}

// Order is the order that the page was opened in.
func (p Page) Order() Order { return p.order }

// OpenedIn reports whether the page was opened in order.
func (p Page) OpenedIn(order Order) bool { return p.order.Name == order.Name }

// NamesLimit reports whether the request says how many rows the page holds.
func (p Page) NamesLimit() bool { return p.query.Has(limitKey) }

// Fetch is how many rows the list's query reads for the page: one more than it answers, which shows that
// another page follows.
func (p Page) Fetch() int {
	if p.Limit == 0 {
		return 0
	}
	return p.Limit + 1
}

// Cut answers the page's rows, and the address of the next page or nil on the last one. The rows are the
// Fetch first behind After, in the order. A page with no rows is empty and never nil, which JSON writes as null.
func Cut[T any](page Page, rows []T, place func(T) Place) ([]T, *string) {
	if rows == nil {
		rows = []T{}
	}
	if page.Limit == 0 || len(rows) <= page.Limit {
		return rows, nil
	}
	rows = rows[:page.Limit]
	return rows, page.Next(place(rows[page.Limit-1]), true)
}

// Sort answers as Cut does for a list whose rows Go sorts. The rows are all rows of the list, in any order.
// It sorts them in place.
func Sort[T any](page Page, rows []T, place func(T) Place) ([]T, *string) {
	slices.SortFunc(rows, func(a, b T) int { return page.order.Compare(place(a), place(b)) })
	first := min(page.Offset, len(rows))
	if page.After != nil {
		first = sort.Search(len(rows), func(at int) bool { return page.order.Compare(place(rows[at]), page.After) > 0 })
	}
	rows = rows[first:]
	return Cut(page, rows[:min(len(rows), page.Fetch())], place)
}

// Next is the address of the page behind the row at last, or nil where no row follows or the page holds none.
func (p Page) Next(last Place, follows bool) *string {
	if !follows || p.Limit == 0 {
		return nil
	}
	var address strings.Builder
	address.WriteString(p.path)
	address.WriteByte('?')
	if kept := without(p.query, offsetKey, tokenKey).Encode(); kept != "" {
		address.WriteString(kept)
		address.WriteByte('&')
	}
	address.WriteString(tokenKey)
	address.WriteByte('=')
	address.WriteString(p.token(last))
	next := address.String()
	return &next
}

const (
	tokenVersion = 2
	digestSize   = 8
)

var tokenEncoding = base64.RawURLEncoding.Strict()

func (p Page) token(place Place) string {
	raw := append([]byte{tokenVersion}, digest(p.path)...)
	raw = append(raw, p.filters()...)
	for index, value := range place {
		if !value.held {
			raw = append(raw, 0)
			continue
		}
		raw = append(raw, 1)
		switch p.order.Columns[index].Type {
		case Integer, Time:
			raw = binary.AppendVarint(raw, value.number)
		case UUID:
			id := uuid.MustParse(value.text)
			raw = append(raw, id[:]...)
		default:
			raw = binary.AppendUvarint(raw, uint64(len(value.text)))
			raw = append(raw, value.text...)
		}
	}
	return tokenEncoding.EncodeToString(raw)
}

const earliestTime = -210866803200000000

func (p Page) readToken(text string) (Place, error) {
	raw, err := tokenEncoding.DecodeString(text)
	if err != nil || len(raw) < 1+2*digestSize || raw[0] != tokenVersion || string(raw[1:1+digestSize]) != string(digest(p.path)) {
		return nil, ErrToken
	}
	if string(raw[1+digestSize:1+2*digestSize]) != string(p.filters()) {
		return nil, ErrFilters
	}
	raw = raw[1+2*digestSize:]
	place := make(Place, len(p.order.Columns))
	for index, column := range p.order.Columns {
		if len(raw) == 0 || raw[0] > 1 || raw[0] == 0 && column.Empty == EmptyNever {
			return nil, ErrToken
		}
		held := raw[0] == 1
		raw = raw[1:]
		if !held {
			continue
		}
		size := 0
		switch column.Type {
		case Integer, Time:
			var number int64
			number, size = binary.Varint(raw)
			if column.Type == Time && number < earliestTime {
				return nil, ErrToken
			}
			place[index] = IntegerValue(number)
		case UUID:
			if size = len(uuid.UUID{}); len(raw) < size {
				return nil, ErrToken
			}
			place[index] = UUIDValue(uuid.UUID(raw[:size]))
		default:
			length, head := binary.Uvarint(raw)
			if head <= 0 || length > uint64(len(raw)-head) {
				return nil, ErrToken
			}
			size = head + int(length)
			value := string(raw[head:size])
			if !utf8.ValidString(value) || strings.Contains(value, "\x00") {
				return nil, ErrToken
			}
			place[index] = TextValue(value)
		}
		if size <= 0 {
			return nil, ErrToken
		}
		raw = raw[size:]
	}
	if len(raw) != 0 {
		return nil, ErrToken
	}
	return place, nil
}

func (p Page) filters() []byte {
	form := []byte(p.order.Name)
	for _, column := range p.order.Columns {
		descending := byte(0)
		if column.Descending {
			descending = 1
		}
		form = append(form, 0, byte(column.Type), descending, byte(column.Empty))
	}
	return digest(without(p.query, limitKey, offsetKey, tokenKey).Encode() + "\n" + string(form))
}

func digest(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	return sum[:digestSize]
}

func without(query url.Values, keys ...string) url.Values {
	kept := make(url.Values, len(query))
	for key, values := range query {
		if !slices.Contains(keys, key) {
			kept[key] = values
		}
	}
	return kept
}
