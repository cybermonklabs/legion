package routing

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"strings"
)

func IncludedPageText(bounds ListBounds, members []string) string {
	least, _, _ := bounds.Limits()
	return fmt.Sprintf("%d to %d (default %d) with %s", least, IncludedPageMax, IncludedPageDefault(bounds), includeMembersText(members, "or"))
}

func RendersEachRowText(members []string) string {
	if len(members) > 1 {
		return ", which render each listed row"
	}
	return ", which renders each listed row"
}

func includeMembersText(members []string, conjunction string) string {
	words := make([]string, len(members))
	for index, member := range members {
		words[index] = "include=" + member
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + conjunction + " " + words[len(words)-1]
}

func IncludedPageDefault(bounds ListBounds) int {
	_, fallback, _ := bounds.Limits()
	if fallback == 0 || fallback > IncludedPageMax {
		return IncludedPageMax
	}
	return fallback
}

const IncludedPageMax = 20

type AsOfKind int

type Read struct {
	Writes         ReadWrites
	RefuseReadOnly bool
	WriteNote      string
	AsOf           AsOfKind
	AtACut         string
}

type ReadWrites int

// AsOfDescription is what the document says of as_of at a route whose reads are read and whose answer at
// a cut can leave out fields. The route refuses an as_of that does not fit with the code malformed.
func AsOfDescription(read Read, fields []absent.Field, malformed string) string {
	switch read.AsOf {
	case AsOfAnswers:
		return " " + strings.Join([]string{read.AtACut, asOfAnswersDescription(malformed), asOfAbsentDescription(fields), asOfCutErrorDescription}, " ")
	case AsOfCaller:
		return " " + asOfCallerDescription
	case AsOfNoHistory:
		if read.Writes == ReadWritesState {
			return " " + asOfNoHistoryWriteDescription
		}
		return " " + asOfNoHistoryDescription
	}
	return ""
}

func asOfAbsentDescription(fields []absent.Field) string {
	if len(fields) == 0 {
		return "At a cut the answer leaves out no member."
	}
	pointers := make([]string, len(fields))
	for index, field := range fields {
		pointers[index] = field.Pointer
	}
	return "At a cut the answer can leave out these members, because the records at the cut do not give them: " +
		strings.Join(pointers, ", ") + ". The answer names each member that it leaves out in the " + contracts.DispatchAsOfAbsentHeader +
		" header, as RFC 6901 JSON Pointers in which * stands for each member of an array. It never writes such a member as null."
}

const (
	AsOfUnset AsOfKind = iota
	AsOfAnswers
	AsOfNoHistory
	AsOfCaller
	AsOfMemberReads
)

const (
	ReadWritesUnset ReadWrites = iota
	ReadWritesNothing
	ReadWritesState
)

func asOfAnswersDescription(malformed string) string {
	return "as_of is an RFC 3339 time with an offset, which Dispatch rounds down to the microsecond: the cut. " +
		"A malformed as_of, a cut later than the database's present time, and a second as_of are 400 " + malformed + ". " +
		"A read-only token that carries a cut reads at its own cut, and Dispatch then reads no as_of of the request. " +
		"An answer at a cut names the cut in the " + contracts.DispatchAsOfHeader + " header, in UTC with six fractional digits."
}

const asOfCallerDescription = "This route describes the caller now and keeps no history. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", except from a read-only token that carries a cut, whose as_of Dispatch does not read. " +
	"It answers a read-only token that carries a cut, and its cut member names that cut. " +
	"A route that answers as_of answers such a token as of its cut. " +
	"GET /api/v1/whoami and GET /api/v2/me both report the caller's current identity for this token. " +
	"The reads of several records pass that token to each single read named. " +
	"Other GET reads that hold no history, except caller-introspection routes, refuse it with 403 " + contracts.DispatchAsOfTokenNotServed + ". " +
	"GET /ws/live and GET /ws/doc/{room} also return that refusal."

const asOfCutErrorDescription = "Dispatch dates each write by the start of its transaction, and records no time at which a write committed. " +
	"So a write that began before the cut and committed after it reads as made at its start. " +
	"In a sample of production's access log, the write requests of 2026-11-16 to 2026-11-19, the longest took 47 s. " +
	"Production's event log held an event 249 s older than an event with a lower id."

const asOfNoHistoryDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", and a read-only token that carries a cut with 403 " +
	contracts.DispatchAsOfTokenNotServed + "."

const asOfNoHistoryWriteDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ". " +
	"As a GET that writes, it refuses every read-only token with 403 " + contracts.DispatchReadOnlyToken + ", a token that carries a cut too."
