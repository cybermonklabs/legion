package textparts

import (
	"fmt"
	"strconv"
	"strings"
)

// List is a list as its text shows it. Starts are the bytes where its items start, and Sign is the
// bullet or the delimiter after each number. First is the number of its first item, and 0 where it has
// bullets. Gap is the line ends between two items, and empty where it has one item.
type List struct {
	Starts    []int
	Sign, Gap string
	First     int
}

// Items answers the items of a list that stands alone in text, without empty lines around it. ok is
// false where the lines alone do not show where each item starts and that one item says nothing of how
// another reads: an item that is not indented below its sign, two signs, a tab, or empty lines that do
// not stand between each item and the next.
func Items(text string) (list List, ok bool) {
	content, blanks, spaced, empty := 0, 0, false, false
	for at := 0; at < len(text); {
		line := firstLine(text[at:])
		if blank(line) {
			blanks++
			at += len(line)
			continue
		}
		if spaces := len(line) - len(strings.TrimLeft(line, " ")); spaces > 0 || line[0] == '\t' {
			if len(list.Starts) == 0 || spaces < content || empty && blanks > 0 {
				return List{}, false
			}
			spaced = spaced || blanks > 0
		} else {
			sign, number, width, opens := itemSign(line)
			if !opens || len(list.Starts) > 0 && sign != list.Sign {
				return List{}, false
			}
			if gap := strings.Repeat("\n", blanks+1); len(list.Starts) == 0 {
				list.Sign, list.First = sign, number
			} else if list.Gap == "" {
				list.Gap = gap
			} else if gap != list.Gap {
				return List{}, false
			}
			list.Starts, content, empty = append(list.Starts, at), width, len(strings.TrimRight(line, " \t\n")) < width
		}
		blanks = 0
		at += len(line)
	}
	if len(list.Starts) == 0 || list.Starts[0] > 0 || blanks > 0 || len(list.Gap) > 2 || spaced && list.Gap == "\n" {
		return List{}, false
	}
	return list, true
}

// itemSign answers the sign of the item that line opens, its number, and the column of its content.
func itemSign(line string) (sign string, number, content int, ok bool) {
	line = strings.TrimSuffix(line, "\n")
	digits := len(line) - len(strings.TrimLeft(line, "0123456789"))
	if !opensItem(line) {
		return "", 0, 0, false
	}
	after := line[digits+1:]
	text := strings.TrimLeft(after, " ")
	spaces := len(after) - len(text)
	if strings.HasPrefix(text, "\t") {
		return "", 0, 0, false
	}
	if text == "" || spaces > 4 {
		spaces = 1
	}
	number, _ = strconv.Atoi(line[:digits])
	return line[digits : digits+1], number, digits + 1 + spaces, true
}

// OpenItems counts the lines of text that open an item and are not indented.
func OpenItems(text string) (count int) {
	for line := range strings.Lines(text) {
		if !indented(line) && opensItem(line) {
			count++
		}
	}
	return count
}

const itemSum = 9

// ItemsAlone answers the items to read of the list stored, in order, where next stands in its place
// and has more or fewer items. A part can hold no item of stored, or none of next. Its ranges count
// from the start of stored and of next, with the Gap of the list after their last item. A reader reads
// each part as a list of its own, with the item before it and the item after it where there is one,
// and has to find the Sign, the Gap and the number of its first item in what it then writes. It reads
// the whole list where ok is false, such as where a later item of a numbered list gets another number.
func ItemsAlone(stored, next string) (list List, parts []Part, ok bool) {
	stored, next = strings.TrimRight(stored, "\n"), strings.TrimRight(next, "\n")
	list, isList := Items(stored)
	now, staysList := Items(next)
	if !isList || !staysList || list.Sign != now.Sign || list.First != now.First || list.Gap != now.Gap || list.Gap == "" || len(list.Starts) == len(now.Starts) {
		return list, nil, false
	}
	numbers := map[string]int{}
	f := &finder{stored: list.sums(stored+list.Gap, numbers), text: now.sums(next+list.Gap, numbers), opening: firstLine, blocks: make([]Block, len(list.Starts))}
	for index := range f.blocks {
		f.blocks[index].Range = Range{itemSum * index, itemSum * (index + 1)}
	}
	for _, h := range f.differing() {
		from, to := h.start/itemSum, h.end/itemSum
		if h.from == 0 && h.to == len(list.Starts) || list.numbered() && h.to < len(list.Starts) && h.to-h.from != to-from {
			return list, nil, false
		}
		parts = append(parts, Part{
			Stored: Range{list.start(h.from, stored+list.Gap), list.start(h.to, stored+list.Gap)},
			New:    Range{now.start(from, next+list.Gap), now.start(to, next+list.Gap)},
		})
	}
	return list, parts, true
}

func (l List) numbered() bool { return l.Sign == "." || l.Sign == ")" }

func (l List) start(item int, text string) int {
	if item == len(l.Starts) {
		return len(text)
	}
	return l.Starts[item]
}

// sums has a line of itemSum bytes for each item of text, the same one for the same item.
func (l List) sums(text string, numbers map[string]int) string {
	var out strings.Builder
	for index, start := range l.Starts {
		item := text[start:l.start(index+1, text)]
		if _, known := numbers[item]; !known {
			numbers[item] = len(numbers)
		}
		fmt.Fprintf(&out, "%0*d\n", itemSum-1, numbers[item])
	}
	return out.String()
}
