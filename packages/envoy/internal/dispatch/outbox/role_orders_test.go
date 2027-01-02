package outbox

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// An order is one course of events around a post for a role: what the first try reads, how it ends, who
// holds the role after it, and what comes next. Session a holds the role at the first try, and is away where
// the role service keeps the post. Session f follows the comment's thread, has had nothing of the mention,
// and is the role's next holder where there is one. Session c takes the issue's role once a has left it.
type (
	orderRead   string
	orderTry    string
	orderThen   string
	orderNext   string
	orderReader string
	orderCopies string
)

const (
	readsHolder   orderRead = "reads a"
	readsNoMode   orderRead = "reads a without the mode"
	readsNobody   orderRead = "reads nobody"
	readsNoAnswer orderRead = "reads no answer"

	tryDelivered     orderTry = "delivered"
	tryLost          orderTry = "delivered, the answer lost"
	tryVanished      orderTry = "the request lost"
	tryKept          orderTry = "kept"
	tryNothing       orderTry = "took nothing"
	repliedDelivered orderTry = "delivered, and a replies before the answer"
	repliedLost      orderTry = "delivered, and a replies, the answer lost"
	stoppedBefore    orderTry = "stopped before the send"
	stoppedDelivered orderTry = "delivered, stopped before the record"
	stoppedKept      orderTry = "kept, stopped before the record"
	stoppedNothing   orderTry = "took nothing, stopped before the record"
	tryUnread        orderTry = "delivered to a, which has not read it"

	thenStays    orderThen = "a stays"
	thenLeaves   orderThen = "a leaves"
	thenGives    orderThen = "a gives the role to f"
	thenReplaced orderThen = "a leaves and f takes the role"
	thenReads    orderThen = "a reads what was kept and gives the role to f"
	thenAway     orderThen = "a is away until all is done"
	thenReturned orderThen = "f takes the role, reads what was kept and gives the role back to a"
	thenBack     orderThen = "a gives the role up until all is done"

	nextTry       orderNext = "tried again"
	nextNothing   orderNext = "tried again, which takes nothing"
	nextAnswered  orderNext = "tried again, and f replies before the answer"
	nextUnread    orderNext = "tried again, and a, which was handed it, gives the role to f with the post unread once all is done"
	nextTurn      orderNext = "the setting turns"
	nextTurnEmpty orderNext = "a try that takes nothing, then the setting turns"
	nextRetry     orderNext = "a person's Retry"
	nextRetryEnds orderNext = "a person's Retry, which is kept and expires"
	nextReply     orderNext = "a replies"
	nextLateReply orderNext = "tried again, and then a replies"
	nextAge       orderNext = "its time runs out"

	// aFollows and aHoldsRoute are how a comment also comes to a, as a copy of its event. A post of the
	// messages route starts a thread of its own, so it has no other copy, and neither has one that an older
	// build wrote.
	aFollows       orderReader = "a follows the thread"
	aHoldsRoute    orderReader = "a holds the issue's role"
	noCopies       orderReader = "a message"
	carriedMessage orderReader = "a message of an older build"

	copiesDuring orderCopies = "copies go during the first try"
	copiesSecond orderCopies = "copies go during the second"
	copiesLast   orderCopies = "copies go once the mention has ended"
	copiesNone   orderCopies = ""
)

type order struct {
	fromListener bool
	reader       orderReader
	copies       orderCopies
	read         orderRead
	try          orderTry
	then         orderThen
	next         orderNext
}

func (o order) String() string {
	from := "service"
	if o.fromListener {
		from = "listener"
	}
	parts := []string{"at " + from, string(o.reader)}
	if o.copies != copiesNone {
		parts = append(parts, string(o.copies))
	}
	return strings.Join(append(parts, string(o.read), string(o.try), string(o.then), string(o.next)), "; ")
}

func (o order) replies() bool { return o.next == nextReply || o.next == nextLateReply }

func (o order) turns() bool { return o.next == nextTurn || o.next == nextTurnEmpty }

func (o order) hasCopies() bool { return o.reader == aFollows || o.reader == aHoldsRoute }

// ends is whether the first try settles the post, so that Dispatch has nothing left to try.
func (o order) ends() bool {
	return slices.Contains([]orderTry{tryDelivered, tryKept, repliedDelivered, repliedLost}, o.try)
}

// answerLost is whether nobody can say after the first try whether a session has the post.
func (o order) answerLost() bool {
	return slices.Contains([]orderTry{tryLost, tryVanished, stoppedDelivered, stoppedKept, stoppedNothing}, o.try)
}

// orderPart is a part of the orders: the message ones, or those of a comment by when its copies go, by how the
// comment also comes to a, and by whether the first try's answer is lost.
type orderPart int

const (
	ofMessages orderPart = iota
	ofCarriedMessages
	besideFollower
	besideFollowerLost
	besideRoute
	besideRouteLost
	beforeFollower
	beforeFollowerLost
	beforeRoute
	beforeRouteLost
	endedFollower
	endedFollowerLost
	endedRoute
	endedRouteLost
	orderPartCount
)

var orderParts = [orderPartCount]struct {
	copies orderCopies
	reader orderReader
	// tries is which first tries the part plays, by whether their answer is lost.
	tries func(lost bool) bool
}{
	ofMessages:         {copiesNone, noCopies, func(bool) bool { return true }},
	ofCarriedMessages:  {copiesNone, carriedMessage, func(bool) bool { return true }},
	besideFollower:     {copiesDuring, aFollows, answerCame},
	besideFollowerLost: {copiesDuring, aFollows, answerWasLost},
	besideRoute:        {copiesDuring, aHoldsRoute, answerCame},
	besideRouteLost:    {copiesDuring, aHoldsRoute, answerWasLost},
	beforeFollower:     {copiesSecond, aFollows, answerCame},
	beforeFollowerLost: {copiesSecond, aFollows, answerWasLost},
	beforeRoute:        {copiesSecond, aHoldsRoute, answerCame},
	beforeRouteLost:    {copiesSecond, aHoldsRoute, answerWasLost},
	endedFollower:      {copiesLast, aFollows, answerCame},
	endedFollowerLost:  {copiesLast, aFollows, answerWasLost},
	endedRoute:         {copiesLast, aHoldsRoute, answerCame},
	endedRouteLost:     {copiesLast, aHoldsRoute, answerWasLost},
}

func answerCame(lost bool) bool    { return !lost }
func answerWasLost(lost bool) bool { return lost }

// orderHalf is the half of a part that one test plays: the orders whose first try reads a as the role's holder, or
// those where it reads nobody or no answer. What is read divides each part about evenly.
type orderHalf int

const (
	readHolder orderHalf = iota
	readNone
	orderHalfCount
)

func (o order) half() orderHalf {
	if o.read == readsHolder || o.read == readsNoMode {
		return readHolder
	}
	return readNone
}

type (
	// orderCounts is one number for each orderPart.
	orderCounts [orderPartCount]int
	// halfCounts is one number for each half of each orderPart.
	halfCounts [orderPartCount][orderHalfCount]int
)

// counted is the part whose numbers p has. A message that an older build wrote has the orders and the ends of one
// that this build writes.
func (p orderPart) counted() orderPart {
	if p == ofCarriedMessages {
		return ofMessages
	}
	return p
}

func (c orderCounts) of(part orderPart) int { return c[part.counted()] }

func (c halfCounts) of(part orderPart, half orderHalf) int { return c[part.counted()][half] }

type impossibleOrder struct {
	why    string
	orders orderCounts
	is     func(o order) bool
}

// impossibleOrders are the orders that cannot happen. The first reason that fits an order leaves it out, and
// orders is how many each leaves out of a whole part.
var impossibleOrders = []impossibleOrder{
	{"the first try settled the post, so nothing of it is left to try or to run out, and only copies that are still owed to turn", orderCounts{ofMessages: 1152, besideFollower: 1152, besideRoute: 1152, beforeFollower: 960, beforeRoute: 960, endedFollower: 960, endedRoute: 960}, func(o order) bool {
		turns := o.next == nextTurn && (o.copies == copiesSecond || o.copies == copiesLast)
		return o.ends() && !turns && o.next != nextTry && o.next != nextRetry && o.next != nextReply
	}},
	{"nothing was kept for a to read", orderCounts{ofMessages: 528, besideFollower: 222, besideFollowerLost: 306, besideRoute: 222, besideRouteLost: 306, beforeFollower: 248, beforeFollowerLost: 306, beforeRoute: 248, beforeRouteLost: 306, endedFollower: 248, endedFollowerLost: 306, endedRoute: 248, endedRouteLost: 306}, func(o order) bool {
		return o.then == thenReads && (o.try != tryKept && o.try != stoppedKept || o.read == readsNoMode)
	}},
	{"a session that is gone or away replies to nothing", orderCounts{ofMessages: 432, besideFollower: 192, besideFollowerLost: 240, besideRoute: 192, besideRouteLost: 240, beforeFollower: 192, beforeFollowerLost: 240, beforeRoute: 192, beforeRouteLost: 240, endedFollower: 192, endedFollowerLost: 240, endedRoute: 192, endedRouteLost: 240}, func(o order) bool {
		return o.replies() && (o.then == thenLeaves || o.then == thenReplaced || o.then == thenAway)
	}},
	{"a session that has nothing replies to nothing, and one that has replied has no more to say", orderCounts{ofMessages: 190, besideFollower: 106, besideFollowerLost: 84, besideRoute: 106, besideRouteLost: 84, beforeFollower: 106, beforeFollowerLost: 84, beforeRoute: 106, beforeRouteLost: 84, endedFollower: 106, endedFollowerLost: 84, endedRoute: 106, endedRouteLost: 84}, func(o order) bool {
		reads := (o.then == thenStays || o.then == thenReads) && (o.try == tryKept || o.try == stoppedKept) && o.read != readsNoMode
		return o.replies() && !slices.Contains([]orderTry{tryDelivered, tryLost, stoppedDelivered}, o.try) && !reads
	}},
	{"f does not hold the role, so it has no post to reply to", orderCounts{ofMessages: 168, besideFollower: 48, besideFollowerLost: 120, besideRoute: 48, besideRouteLost: 120, beforeFollower: 48, beforeFollowerLost: 120, beforeRoute: 48, beforeRouteLost: 120, endedFollower: 48, endedFollowerLost: 120, endedRoute: 48, endedRouteLost: 120}, func(o order) bool {
		return o.next == nextAnswered && (o.then == thenStays || o.then == thenLeaves || o.then == thenAway)
	}},
	{"an order that stays at listener is not this rule's", orderCounts{ofMessages: 855, besideFollower: 356, besideFollowerLost: 499, besideRoute: 356, besideRouteLost: 499, beforeFollower: 356, beforeFollowerLost: 499, beforeRoute: 356, beforeRouteLost: 499, endedFollower: 356, endedFollowerLost: 499, endedRoute: 356, endedRouteLost: 499}, func(o order) bool {
		return o.fromListener && !o.turns()
	}},
	{"a reply before the listener's answer is not this rule's", orderCounts{beforeFollower: 40, beforeRoute: 40, endedFollower: 40, endedRoute: 40}, func(o order) bool {
		return o.fromListener && (o.try == repliedDelivered || o.try == repliedLost)
	}},
	{"the listener keeps a post for a role that nobody holds, and a holds this one", orderCounts{ofMessages: 46, besideFollowerLost: 46, besideRouteLost: 46, beforeFollower: 23, beforeFollowerLost: 46, beforeRoute: 23, beforeRouteLost: 46, endedFollower: 23, endedFollowerLost: 46, endedRoute: 23, endedRouteLost: 46}, func(o order) bool {
		return o.fromListener && (o.try == tryKept || o.try == stoppedKept)
	}},
	{"the listener's way ends or keeps a post at a read that finds no mode or nobody, with no send, so only copies that are still owed are left to turn", orderCounts{ofMessages: 120, besideFollower: 40, besideFollowerLost: 80, besideRoute: 40, besideRouteLost: 80, beforeFollower: 40, beforeFollowerLost: 80, beforeRoute: 40, beforeRouteLost: 80, endedFollower: 40, endedFollowerLost: 80, endedRoute: 40, endedRouteLost: 80}, func(o order) bool {
		turns := o.try == tryNothing && o.next == nextTurn && (o.copies == copiesSecond || o.copies == copiesLast)
		return o.fromListener && (o.read == readsNoMode || o.read == readsNobody) && !turns
	}},
	{"the listener is asked nothing after a read without an answer, so Dispatch stops at no answer of it", orderCounts{ofMessages: 10, besideFollowerLost: 10, besideRouteLost: 10, beforeFollowerLost: 10, beforeRouteLost: 10, endedFollowerLost: 10, endedRouteLost: 10}, func(o order) bool {
		return o.fromListener && o.read == readsNoAnswer && o.try == stoppedNothing
	}},
	{"the listener's way ends or keeps a post at a try that finds a gone, or nobody, so that try cannot take nothing", orderCounts{ofMessages: 17, besideFollower: 6, besideFollowerLost: 11, besideRoute: 6, besideRouteLost: 11, beforeFollower: 6, beforeFollowerLost: 11, beforeRoute: 6, beforeRouteLost: 11, endedFollower: 6, endedFollowerLost: 11, endedRoute: 6, endedRouteLost: 11}, func(o order) bool {
		return o.fromListener && o.next == nextTurnEmpty && (o.then == thenLeaves || o.then == thenReplaced && o.read == readsHolder)
	}},
	{"the listener sends to the session that Dispatch read, and to none where it read none", orderCounts{ofMessages: 27, besideFollowerLost: 27, besideRouteLost: 27, beforeFollower: 5, beforeFollowerLost: 27, beforeRoute: 5, beforeRouteLost: 27, endedFollower: 5, endedFollowerLost: 27, endedRoute: 5, endedRouteLost: 27}, func(o order) bool {
		return o.fromListener && o.read != readsHolder && o.try != tryNothing && o.try != stoppedBefore && o.try != stoppedNothing
	}},
}

// namedOrders are orders with a step that says something new in them alone, so everyOrder does not cross that
// step with every other one.
var namedOrders = []order{
	{reader: aFollows, copies: copiesLast, read: readsHolder, try: tryKept, then: thenReturned, next: nextTry},
	{reader: aFollows, copies: copiesLast, read: readsHolder, try: stoppedNothing, then: thenBack, next: nextTry},
	{reader: noCopies, read: readsHolder, try: tryLost, then: thenLeaves, next: nextRetryEnds},
	{reader: carriedMessage, read: readsHolder, try: tryLost, then: thenLeaves, next: nextRetryEnds},
	{reader: aFollows, copies: copiesSecond, read: readsHolder, try: tryLost, then: thenLeaves, next: nextRetryEnds},
	{reader: aFollows, copies: copiesSecond, read: readsHolder, try: stoppedNothing, then: thenBack, next: nextTry},
	{reader: aFollows, copies: copiesSecond, read: readsNoAnswer, try: stoppedNothing, then: thenBack, next: nextTry},
	{reader: aFollows, copies: copiesSecond, read: readsHolder, try: tryVanished, then: thenBack, next: nextTry},
	{reader: aFollows, copies: copiesSecond, read: readsNoAnswer, try: tryVanished, then: thenBack, next: nextTry},
	{reader: aFollows, copies: copiesSecond, read: readsHolder, try: stoppedNothing, then: thenBack, next: nextRetry},
	{reader: aFollows, copies: copiesLast, read: readsNoAnswer, try: tryVanished, then: thenStays, next: nextUnread},
	{reader: aFollows, copies: copiesLast, read: readsHolder, try: tryNothing, then: thenStays, next: nextUnread},
	{reader: aFollows, copies: copiesLast, read: readsHolder, try: tryUnread, then: thenGives, next: nextTry},
}

// everyOrder is every order of part, those of namedOrders last, and how many each row of impossibleOrders leaves
// out.
func everyOrder(part orderPart) (orders []order, left []int) {
	left = make([]int, len(impossibleOrders))
	plays := orderParts[part]
	for _, from := range []bool{false, true} {
		for _, read := range []orderRead{readsHolder, readsNoMode, readsNobody, readsNoAnswer} {
			for _, try := range []orderTry{
				tryDelivered, tryLost, tryVanished, tryKept, tryNothing, repliedDelivered, repliedLost,
				stoppedBefore, stoppedDelivered, stoppedKept, stoppedNothing,
			} {
				for _, then := range []orderThen{thenStays, thenLeaves, thenGives, thenReplaced, thenReads, thenAway} {
					for _, next := range []orderNext{nextTry, nextNothing, nextAnswered, nextTurn, nextTurnEmpty, nextRetry, nextReply, nextLateReply, nextAge} {
						one := order{from, plays.reader, plays.copies, read, try, then, next}
						if !plays.tries(one.answerLost()) {
							continue
						}
						because := slices.IndexFunc(impossibleOrders, func(row impossibleOrder) bool { return row.is(one) })
						if because >= 0 {
							left[because]++
							continue
						}
						orders = append(orders, one)
					}
				}
			}
		}
	}
	for _, one := range namedOrders {
		if one.reader == plays.reader && one.copies == plays.copies && plays.tries(one.answerLost()) {
			orders = append(orders, one)
		}
	}
	return orders, left
}

// orderLimits are the ends that are agreed, each by its name and with how many it excuses. An order that
// fails in another way is a fault.
var orderLimits = []struct {
	name string
	ends halfCounts
	is   func(o order, wrong string) bool
}{
	{"a turn after a kept post or an answer that nobody knows can show the post, or its comment, once more to the session that has it, since each way of sending has keys of its own", halfCounts{ofMessages: {28, 32}, besideFollowerLost: {68, 60}, besideRouteLost: {52, 44}, beforeFollower: {7, 10}, beforeFollowerLost: {68, 60}, beforeRoute: {7, 10}, beforeRouteLost: {52, 44}, endedFollower: {7, 10}, endedFollowerLost: {68, 60}, endedRoute: {7, 10}, endedRouteLost: {52, 44}}, func(o order, wrong string) bool {
		has := "a"
		if (o.try == tryKept || o.try == stoppedKept) && (o.then == thenGives || o.then == thenReplaced) {
			has = "f"
		}
		mayRepeat := slices.Contains([]orderTry{tryLost, stoppedDelivered, stoppedKept}, o.try)
		again := wrong == has+" is shown the comment again as a copy" || o.then == thenAway && shownBoth(wrong)
		return o.turns() && (o.try == tryKept || mayRepeat) && again || o.turns() && mayRepeat && wrong == has+" is shown the post twice"
	}},
	{"after a lost answer and a turn to listener only the session that may have the post is asked, and a comment says that Dispatch does not know", halfCounts{ofMessages: {2, 0}, besideFollowerLost: {2, 0}, besideRouteLost: {2, 0}, beforeFollowerLost: {2, 0}, beforeRouteLost: {2, 0}, endedFollowerLost: {2, 0}, endedRouteLost: {2, 0}}, func(o order, wrong string) bool {
		return !o.fromListener && o.turns() && o.try == tryVanished && o.read == readsHolder && o.then == thenReplaced && strings.HasPrefix(wrong, "nobody has the post")
	}},
	{"after a turn the listener hands a post that names one session to the session that holds the role by then: the named one gets no copy, and the other gets its own copy too", halfCounts{besideFollowerLost: {2, 0}, besideRouteLost: {2, 0}, beforeFollowerLost: {6, 0}, beforeRouteLost: {6, 0}, endedFollowerLost: {6, 0}, endedRouteLost: {6, 0}}, func(o order, wrong string) bool {
		handsOn := !o.fromListener && o.turns() && o.read == readsHolder && o.then == thenGives
		return handsOn && (o.try == tryVanished && wrong == "a misses the comment" ||
			(o.try == tryLost || o.try == tryVanished) && wrong == "f is shown the comment again as a copy")
	}},
	{"a refusal of the listener ends a post, and stands on the attempt's line alone where no answer of the role service was lost", halfCounts{ofMessages: {8, 0}, besideFollower: {8, 0}, besideRoute: {8, 0}, beforeFollower: {15, 0}, beforeRoute: {15, 0}, endedFollower: {15, 0}, endedRoute: {15, 0}}, func(o order, wrong string) bool {
		if o.fromListener {
			return o.turns() && o.read == readsNoMode && (strings.Contains(wrong, "and 0 comments tell of it") || wrong == "nobody has the post, and f holds the role")
		}
		return o.turns() && !o.answerLost() && strings.Contains(wrong, "and 0 comments tell of it")
	}},
	{"a mention that is kept for its role and the copy for the issue's role are two messages, and a session that holds both roles is shown both", halfCounts{besideRoute: {19, 34}, besideRouteLost: {5, 26}, beforeRoute: {17, 32}, beforeRouteLost: {5, 26}, endedRoute: {17, 32}, endedRouteLost: {5, 26}}, func(o order, wrong string) bool {
		kept := o.try == tryKept || o.try == stoppedKept || o.fromListener && o.read == readsNobody ||
			o.then == thenAway && (o.try == tryNothing || o.try == stoppedBefore)
		return kept && o.reader == aHoldsRoute && shownBoth(wrong)
	}},
	{"after a lost answer too, a mention that is then kept and the copy for the issue's role are two messages", halfCounts{besideRouteLost: {22, 26}, beforeRouteLost: {22, 26}, endedRouteLost: {22, 26}}, func(o order, wrong string) bool {
		return o.answerLost() && o.try != stoppedKept && o.then == thenAway && o.reader == aHoldsRoute && shownBoth(wrong)
	}},
	{"where Dispatch stops before it records that the post is kept, and the attempt ends by its age, a copy goes under the post's key, so a session that takes the copy first has the text alone, without the mode and the way to reply", halfCounts{besideFollowerLost: {1, 1}, besideRouteLost: {1, 1}, beforeFollowerLost: {1, 1}, beforeRouteLost: {1, 1}, endedFollowerLost: {1, 1}, endedRouteLost: {1, 1}}, func(o order, wrong string) bool {
		return o.try == stoppedKept && o.then == thenAway && o.next == nextAge && wrong == "a has the text of the post alone, by a copy"
	}},
	{"where Dispatch could not read who held the role at a send whose answer nobody knows, and the attempt ends by its age, the copy of a follower goes under the post's key, and where the follower takes the role later, it has the text alone, without the mode and the way to reply", halfCounts{beforeFollowerLost: {0, 1}, beforeRouteLost: {0, 1}, endedFollowerLost: {0, 1}, endedRouteLost: {0, 1}}, func(o order, wrong string) bool {
		return o.answerLost() && o.read == readsNoAnswer && o.then == thenLeaves && o.next == nextAge && wrong == "f has the text of the post alone, by a copy"
	}},
	{"after an answer that nobody knows and a next try that was kept, each copy goes under a key of its own, since a session that took one under the mention's key before the mention would lose the mention, so the session that has it already is shown the comment again", halfCounts{besideFollowerLost: {18, 6}, beforeFollowerLost: {19, 6}, endedFollowerLost: {18, 6}}, func(o order, wrong string) bool {
		decidedOnceKept := o.then == thenLeaves && o.read != readsNobody || o.then == thenAway && o.read == readsNoMode
		return !o.fromListener && o.answerLost() && o.reader == aFollows && decidedOnceKept && wrong == "a is shown the comment again as a copy"
	}},
	{"where Dispatch's own read found nobody before a send whose answer nobody knows, the mention was most likely kept, so each copy goes under a key of its own, and a session that has the mention after all is shown the comment again", halfCounts{besideFollowerLost: {0, 55}, besideRouteLost: {0, 16}, beforeFollowerLost: {0, 57}, beforeRouteLost: {0, 18}, endedFollowerLost: {0, 57}, endedRouteLost: {0, 18}}, func(o order, wrong string) bool {
		return !o.fromListener && o.answerLost() && o.read == readsNobody && (shownBoth(wrong) || wrong == "f is shown the comment again as a copy")
	}},
	{"a kept mention holds back the copy of that session alone which held the role at the send, by Dispatch's own read, so another one that the mention comes to is shown both", halfCounts{besideFollower: {0, 20}, besideFollowerLost: {0, 15}, beforeFollower: {4, 18}, beforeFollowerLost: {4, 15}, beforeRoute: {4, 6}, beforeRouteLost: {4, 0}, endedFollower: {5, 18}, endedFollowerLost: {4, 15}, endedRoute: {4, 6}, endedRouteLost: {4, 0}}, func(o order, wrong string) bool {
		kept := o.try == tryKept || o.try == stoppedKept || o.fromListener && o.read == readsNobody
		later := slices.Contains([]orderThen{thenGives, thenReplaced, thenReturned}, o.then)
		return kept && later && wrong == "f is shown the comment again as a copy" ||
			(kept || o.then == thenAway) && o.read != readsHolder && o.read != readsNoMode && shownBoth(wrong)
	}},
	{"nothing tells Dispatch which session read a kept post, so that session cannot reply once it gave the role up", halfCounts{ofMessages: {1, 2}, besideFollower: {1, 2}, besideRoute: {1, 2}, beforeFollower: {1, 2}, beforeRoute: {1, 2}, endedFollower: {1, 2}, endedRoute: {1, 2}}, func(o order, wrong string) bool {
		return o.try == tryKept && o.then == thenReads && o.next == nextReply && strings.HasSuffix(wrong, "its reply is refused with 403")
	}},
	{"nothing names the session that has the post, where Dispatch stopped during the send or its own read had not found that session, so it cannot reply once it gave the role up", halfCounts{ofMessages: {4, 6}, besideFollowerLost: {4, 6}, besideRouteLost: {4, 6}, beforeFollowerLost: {4, 6}, beforeRouteLost: {4, 6}, endedFollowerLost: {4, 6}, endedRouteLost: {4, 6}}, func(o order, wrong string) bool {
		unnamed := o.try == stoppedDelivered || o.try == stoppedKept || o.try == tryLost && o.read != readsHolder
		return unnamed && (o.then == thenGives || o.then == thenReads) && o.next == nextReply && strings.HasSuffix(wrong, "its reply is refused with 403")
	}},
	{"after a lost answer the next try reached the role's next holder, and the attempt names that one alone, so the earlier holder has the post and cannot reply", halfCounts{ofMessages: {5, 6}, besideFollowerLost: {5, 6}, besideRouteLost: {5, 6}, beforeFollowerLost: {5, 6}, beforeRouteLost: {5, 6}, endedFollowerLost: {5, 6}, endedRouteLost: {5, 6}}, func(o order, wrong string) bool {
		return o.answerLost() && (o.then == thenGives || o.then == thenReads) && o.next == nextLateReply && strings.HasSuffix(wrong, "its reply is refused with 403")
	}},
	{"a session without the mode can reply to a post whose lost answer and later refusal ended it: the comment then says that Dispatch does not know whether it arrived, and the reply shows that it did", halfCounts{ofMessages: {2, 0}, besideFollowerLost: {2, 0}, besideRouteLost: {2, 0}, beforeFollowerLost: {2, 0}, beforeRouteLost: {2, 0}, endedFollowerLost: {2, 0}, endedRouteLost: {2, 0}}, func(o order, wrong string) bool {
		return o.answerLost() && o.read == readsNoMode && o.next == nextLateReply && wrong == "a comment says that Dispatch does not know whether it arrived, and its attempts ended sent"
	}},
	{"a session that is away while the mention is kept for its role gets no copy, and none later where the role goes to another session", halfCounts{besideFollower: {2, 0}}, func(o order, wrong string) bool {
		return o.try == tryKept && o.reader == aFollows && o.then == thenGives && wrong == "a misses the comment"
	}},
	{"nothing tells Dispatch that a session read a kept mention, so a copy that goes after it gave the role up shows it the comment again", halfCounts{beforeFollower: {3, 0}, endedFollower: {3, 0}}, func(o order, wrong string) bool {
		return o.try == tryKept && o.then == thenReads && wrong == "a is shown the comment again as a copy"
	}},
	{"after an answer that nobody knows a person's Retry goes in the place of that try, which is sent again where the Retry fails, so a copy that goes meanwhile goes under a key of its own, and the session that has the mention already is shown the comment again", halfCounts{besideFollowerLost: {9, 4}, besideRouteLost: {4, 2}, beforeFollowerLost: {9, 4}, beforeRouteLost: {4, 2}, endedFollowerLost: {9, 4}, endedRouteLost: {4, 2}}, func(o order, wrong string) bool {
		return !o.fromListener && o.answerLost() && o.next == nextRetry && wrong == "a is shown the comment again as a copy"
	}},
	{"after an answer that nobody knows, a next try that another session was handed can still come to a third one, where that session gives the role up with the mention unread, so each copy goes under a key of its own, and the session that has the mention already is shown the comment again", halfCounts{besideFollowerLost: {20, 19}, besideRouteLost: {12, 11}, beforeFollowerLost: {20, 19}, beforeRouteLost: {12, 11}, endedFollowerLost: {20, 19}, endedRouteLost: {12, 11}}, func(o order, wrong string) bool {
		handedOn := slices.Contains([]orderThen{thenGives, thenReplaced, thenReads}, o.then) &&
			slices.Contains([]orderNext{nextTry, nextNothing, nextReply, nextLateReply}, o.next)
		return !o.fromListener && o.answerLost() && handedOn && wrong == "a is shown the comment again as a copy"
	}},
	{"the known end 4, \"the copy is missed\": the session that Dispatch's attempt names gets no copy, so where it gives the role up with the mention unread, the next holder gets the mention and the named session nothing", halfCounts{endedFollower: {2, 0}, endedFollowerLost: {0, 1}}, func(o order, wrong string) bool {
		return (o.next == nextUnread || o.try == tryUnread) && wrong == "a misses the comment"
	}},
	{"the known end 1, a request that a session can see twice: it takes the role after another session was handed the mention and gave the role up without reading it, before this session's own copy went", halfCounts{endedFollower: {1, 0}}, func(o order, wrong string) bool {
		return o.try == tryUnread && o.then == thenGives && wrong == "f is shown the comment again as a copy"
	}},
}

// shownBoth is whether wrong says that a was shown the post and a copy, in either order.
func shownBoth(wrong string) bool {
	return wrong == "a is shown the comment again as a copy" || wrong == "a is shown the post after its copy, which came while it held the role"
}

func orderLimit(o order, wrong string) string {
	for _, limit := range orderLimits {
		if limit.is(o, wrong) {
			return limit.name
		}
	}
	return ""
}

// Each half of a part has a small target of its own in BUILD.bazel. Its orders run side by side, and their time is
// their own (playOrders), so no other test runs beside them.

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsARolesMessageWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, ofMessages, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsARolesMessageWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, ofMessages, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsARolesCarriedMessageWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, ofCarriedMessages, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsARolesCarriedMessageWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, ofCarriedMessages, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollowerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideFollower, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollowerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideFollower, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollowerAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideFollowerLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollowerAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideFollowerLost, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARouteWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideRoute, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARouteWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideRoute, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARouteAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideRouteLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARouteAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, besideRouteLost, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollowerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeFollower, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollowerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeFollower, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollowerAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeFollowerLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollowerAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeFollowerLost, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARouteWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeRoute, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARouteWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeRoute, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARouteAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeRouteLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARouteAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, beforeRouteLost, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfALookedUpRouteAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playOrders(t, beforeRouteLost, readHolder, true)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfALookedUpRouteAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playOrders(t, beforeRouteLost, readNone, true)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollowerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedFollower, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollowerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedFollower, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollowerAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedFollowerLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollowerAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedFollowerLost, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARouteWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedRoute, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARouteWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedRoute, readNone)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARouteAfterALostAnswerWhereTheHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedRouteLost, readHolder)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARouteAfterALostAnswerWhereNoHolderIsRead(t *testing.T) {
	playEveryOrder(t, endedRouteLost, readNone)
}

var ordersPlayed = halfCounts{ofMessages: {612, 596}, besideFollower: {232, 238}, besideFollowerLost: {379, 358}, besideRoute: {232, 238}, besideRouteLost: {379, 358}, beforeFollower: {283, 285}, beforeFollowerLost: {383, 360}, beforeRoute: {283, 285}, beforeRouteLost: {379, 358}, endedFollower: {286, 285}, endedFollowerLost: {380, 359}, endedRoute: {283, 285}, endedRouteLost: {379, 358}}

// playEveryOrder plays the orders of a half of part side by side in a few worlds, with the comment's recipients
// recorded by its write. It fails where another number of orders ran, or where a reason leaves out or a limit
// excuses another number than it says, so that no change of them takes orders away unseen.
func playEveryOrder(t *testing.T, part orderPart, half orderHalf) {
	t.Helper()
	playOrders(t, part, half, false)
}

func playOrders(t *testing.T, part orderPart, half orderHalf, byLookup bool) {
	t.Helper()
	const worlds = 4
	orders, left := everyOrder(part)
	for index, row := range impossibleOrders {
		if want := row.orders.of(part); left[index] != want {
			t.Errorf("%d orders are left out, want %d: %s", left[index], want, row.why)
		}
	}
	orders = slices.DeleteFunc(orders, func(o order) bool { return o.half() != half })
	var mu sync.Mutex
	ran, limits := 0, map[string]int{}
	began := time.Now()
	t.Run("worlds", func(t *testing.T) {
		for first := range worlds {
			t.Run(fmt.Sprint(first+1), func(t *testing.T) {
				t.Parallel()
				world := newOrderWorld(t)
				if byLookup {
					world.broker.LeaveRecipients()
				}
				for index := first; index < len(orders); index += worlds {
					wrong := world.run(t, orders[index])
					mu.Lock()
					ran++
					for _, one := range wrong {
						if limit := orderLimit(orders[index], one); limit != "" {
							limits[limit]++
							continue
						}
						t.Errorf("%s => %s", orders[index], one)
					}
					mu.Unlock()
				}
			})
		}
	})
	for _, limit := range orderLimits {
		if want := limit.ends.of(part, half); limits[limit.name] != want {
			t.Errorf("%d ends are within a limit, want %d: %s", limits[limit.name], want, limit.name)
		}
	}
	t.Logf("ran %d orders in %s", ran, time.Since(began).Round(time.Second))
	if want := ordersPlayed.of(part, half); ran != want {
		t.Errorf("ran %d orders, want %d", ran, want)
	}
}
