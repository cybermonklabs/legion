package typescript_test

import (
	"hash/fnv"
	"math"
	"testing"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// client is the TypeScript library as the player drives it. Each order goes to the program as one line, and what the
// library does for it comes back before the clock of the run can move.
type client struct {
	*program
	t    testing.TB
	out  *runs.Outside
	env  runs.Env
	over bool

	last  float64
	at    time.Time
	times map[float64]time.Time

	next  float64
	armed int
	timer *time.Timer

	stands map[string]bool
}

var _ runs.Client = (*client)(nil)

func startIn(t testing.TB, p *program) runs.Start {
	return func(out *runs.Outside, env runs.Env) runs.Client {
		c := &client{program: p, t: t, out: out, env: env, times: map[float64]time.Time{}, stands: map[string]bool{}}
		seed := fnv.New32a()
		_, _ = seed.Write([]byte(env.Process))
		p.mu.Lock()
		p.plays = c
		p.mu.Unlock()
		presence, err := native.EncodePresence(env.Presence)
		if err != nil {
			t.Error(err)
		}
		c.tell(order{
			Do: "start", Seed: seed.Sum32(), Session: env.Session, Process: env.Process, Presence: string(presence), Saved: c.savedWords(env.Saved),
		})
		return c
	}
}

func (c *client) Rights(rights string) {
	c.mu.Lock()
	c.env.Rights = rights
	c.mu.Unlock()
	c.tell(order{Do: "rights"})
}

func (c *client) Up(conn int) {
	c.mu.Lock()
	rights := c.env.Rights
	c.mu.Unlock()
	c.tell(order{Do: "up", Conn: conn, Rights: scopeOf(c.out.Authority(rights)), Context: c.out.ContextID(rights)})
}

func (c *client) Down(conn int) { c.tell(order{Do: "down", Conn: conn}) }

func (c *client) Live(conn int, headers map[string][]string, body []byte) {
	c.tell(order{Do: "live", Conn: conn, Headers: headers, Body: body})
}

func (c *client) Change(changes ...runs.Change) {
	c.tell(order{Do: "change", Changes: changesTo(changes)})
}

func (c *client) Status() runs.Status {
	said := c.tell(order{Do: "status"}).Status
	if said == nil {
		return runs.Status{}
	}
	return c.statusFrom(*said)
}

func (c *client) Stop(within time.Duration) { c.tell(order{Do: "stop", Within: bound(within)}) }

func (c *client) End(within time.Duration) { c.tell(order{Do: "end", Within: bound(within)}) }

func (c *client) Crash() {
	c.tell(order{Do: "crash"})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.over = true
	c.arm(nil)
}

// tell says one order and carries out all that the library does for it. What comes back is the word that ends it.
func (c *client) tell(o order) act {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.locked(o)
}

func (c *client) locked(o order) act {
	if c.over || c.plays != c {
		return act{}
	}
	o.Now = c.now(o.Now)
	c.orders(o)
	for !c.over {
		a, err := c.hear()
		switch {
		case err != nil:
			c.broken("the program of the library: %v", err)
		case a.Do == "done":
			c.arm(a.Next)
			return a
		default:
			c.carryOut(a)
		}
	}
	return act{}
}

func (c *client) orders(o order) {
	if err := c.say(o); err != nil {
		c.broken("the program of the library: %v", err)
	}
}

func (c *client) broken(format string, args ...any) {
	c.t.Errorf(format, args...)
	c.over = true
	c.arm(nil)
}

func (c *client) carryOut(a act) {
	switch a.Do {
	case "call":
		c.out.Call(a.Conn, a.Verb, a.Context, []byte(a.Body), func(raw []byte) { c.tell(order{Do: "answer", Call: a.Call, Body: raw}) })
	case "give":
		c.give(a)
	case "save":
		c.out.Save(c.newsFrom(*a.News), func(err error) { c.tell(order{Do: "saved", Save: a.Save, Failed: err != nil}) })
	case "whole":
		c.out.WholeList(func(changes []runs.Change, known bool) {
			c.tell(order{Do: "whole", Whole: a.Whole, Changes: changesTo(changes), Known: known})
		})
	case "tell":
		c.hears(*a.Notice)
	default:
		c.broken("the library %s: %s", a.Do, a.Text)
	}
}

// give lets go of the program while the host takes the item, since the host can stop or end the library from inside.
func (c *client) give(a act) {
	given := c.itemFrom(*a.Item)
	c.mu.Unlock()
	taken := c.out.Give(given, a.Number, func(answer runs.Answer) int {
		return c.tell(order{Do: "word", Give: a.Give, Word: words[answer]}).Number
	})
	c.mu.Lock()
	if !c.over {
		c.orders(order{Do: "given", Taken: taken, Now: c.now(0)})
	}
}

// now gives each time of the run a number of milliseconds of its own, in their order, from least on. It is never
// below the time that it stands for, so that no pause of the library ends early.
func (c *client) now(least float64) float64 {
	at := time.Now()
	if at.Equal(c.at) && least <= c.last {
		return c.last
	}
	ms := max(millis(at), least)
	if ms <= c.last {
		ms = math.Nextafter(c.last, math.Inf(1))
	}
	c.last, c.at, c.times[ms] = ms, at, at
	return ms
}

func (c *client) time(ms float64) time.Time {
	if at, ok := c.times[ms]; ok {
		return at
	}
	return timeOf(ms)
}

// timeOf is the first time that is not before ms.
func timeOf(ms float64) time.Time {
	whole, part := math.Modf(ms)
	return time.UnixMilli(int64(whole)).Add(time.Duration(math.Ceil(part * float64(time.Millisecond))))
}

// millis is the first number of milliseconds that is not before at.
func millis(at time.Time) float64 {
	whole := at.UnixMilli()
	ms := float64(whole) + float64(at.Sub(time.UnixMilli(whole)))/float64(time.Millisecond)
	if timeOf(ms).Before(at) {
		ms = math.Nextafter(ms, math.Inf(1))
	}
	return ms
}

// arm sets the one timer for the first that the library waits for.
func (c *client) arm(next *float64) {
	if next != nil && c.timer != nil && *next == c.next {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.armed++
	if next == nil || c.over {
		return
	}
	armed, due := c.armed, *next
	c.next = due
	c.timer = time.AfterFunc(max(time.Until(timeOf(due)), 0), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if armed == c.armed {
			c.timer = nil
			c.locked(order{Do: "time", Now: due})
		}
	})
}
