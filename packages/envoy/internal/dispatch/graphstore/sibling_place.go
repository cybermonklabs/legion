package graphstore

import (
	"fmt"
	"strings"
	"time"
)

// SiblingPlaceSQL is the place of a node among the nodes that stand under the same node of an
// issue's conversation tree, or among the tree's roots: the SQL expression rank, the node's
// current rank value, where it has one, else the time madeAt it was made as 20 digits of UTC
// microseconds followed by the 32 hex digits of its uuid id. Places compare byte by byte (collate
// "C"); a node written with no wish for its place has no rank, so it stands after every sibling
// made before it, and a node written right after a sibling has a rank between that sibling's place
// and the next one's (rank.Between). The id makes the place of every node without a rank its own,
// so there is room between any two.
func SiblingPlaceSQL(rank, madeAt, id string) string {
	return `coalesce(` + rank + `, to_char(` + madeAt + ` at time zone 'UTC', 'YYYYMMDDHH24MISSUS') || replace((` + id + `)::text, '-', ''))`
}

// SiblingPlaceTime is the place SiblingPlaceSQL gives a node with no rank made at at whose id is id.
func SiblingPlaceTime(at time.Time, id string) string {
	at = at.UTC()
	return fmt.Sprintf("%s%06d%s", at.Format("20060102150405"), at.Nanosecond()/int(time.Microsecond), strings.ReplaceAll(id, "-", ""))
}
