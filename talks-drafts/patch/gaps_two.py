import re
p='/legion/scratch/tmp/talks/m/twobuild_conversation_marks_test.go'
s=open(p).read()
def one(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
s=s.replace('conversationsOfAda','conversationsOfPerson').replace('tryAda(','tryPerson(')
one('''type conversationsOfPerson struct {
	builds   *twoBuilds
''','''type conversationsOfPerson struct {
	person   string
	builds   *twoBuilds
''')
one('''	replies  atomic.Int64

''','''	replies  atomic.Int64
	stored   sync.Map

''')
one('''	c := &conversationsOfPerson{builds: builds,''','''	c := &conversationsOfPerson{person: conversationPerson, builds: builds,''')
one('''asUser(conversationPerson))''','''asUser(c.person))''')
one('''	var stored struct {
		Body      string `json:"body"`
''','''	var stored struct {
		ID        string `json:"id"`
		Body      string `json:"body"`
''')
one('''		return fmt.Errorf("the %s answers the reply %q with %s, want it stored as a new one", c.builds.buildName(p), body, answer)
	}
	return nil
}
''','''		return fmt.Errorf("the %s answers the reply %q with %s, want it stored as a new one", c.builds.buildName(p), body, answer)
	}
	earlier, _ := c.stored.LoadOrStore(root, []string{})
	c.stored.Store(root, append(slices.Clone(earlier.([]string)), stored.ID))
	return nil
}

func (c *conversationsOfPerson) newest(root string, count int) []string {
	stored, _ := c.stored.Load(root)
	replies, _ := stored.([]string)
	return replies[max(len(replies)-count, 0):]
}
''')
one('''type conversationMarks struct {
	dismissed bool
	unread    int
}
''','''type conversationMarks struct {
	dismissed bool
	unread    int
	replies   string
}
''')
one('''conversationMarks{unread: len(row.Unread)}
''','''conversationMarks{unread: len(row.Unread), replies: strings.Join(row.Unread, " ")}
''')
one('''conversationMarks{dismissed: true, unread: len(row.Unread)}
''','''conversationMarks{dismissed: true, unread: len(row.Unread), replies: strings.Join(row.Unread, " ")}
''')
one('''		want.marks[root] = stands
''','''		stands.replies = strings.Join(c.newest(root, stands.unread), " ")
		want.marks[root] = stands
''')
one('''	"slices"
	"sync/atomic"
''','''	"slices"
	"strings"
	"sync"
	"sync/atomic"
''')
one('''// each mark is stored within the bound, with no deadlock, in the tables of both builds.
''','''// each mark is stored within the bound, with no deadlock, in the tables of both builds. Another person marks a conversation that
// nobody else marks, on one build and then on the other, and after each mark both builds show what it must leave.
''')
one('''	seed := uint64(time.Now().UnixNano())
''','''	alone := &conversationsOfPerson{person: "bela", builds: c.builds, listener: c.listener, older: c.older, newer: c.newer}
	const agentOfOne = "session-of-one-client"
	own, err := alone.tryBegin(c.older, agentOfOne)
	if err != nil {
		t.Fatal(err)
	}
	c.awaitDelivered(t, own)
	stands := func(after, state string, unread ...string) error {
		for _, server := range servers {
			rows, err := alone.tryList(server, state)
			if err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Root != own || !slices.Equal(rows[0].Unread, unread) {
				return fmt.Errorf("after %s, the %s lists %v as %s, want %s with the unread replies %q", after, c.builds.buildName(server), rows, state, own, unread)
			}
		}
		return nil
	}
	markAlone := func(turn int) error {
		first, second := servers[turn%2], servers[(turn+1)%2]
		if err := alone.tryReply(first, agentOfOne, own); err != nil {
			return err
		}
		reply := alone.newest(own, 1)
		if err := stands("a reply", "inbox", reply...); err != nil {
			return err
		}
		if err := alone.tryMarkAgent(second, agentOfOne, map[string]any{"read_replies": reply}); err != nil {
			return err
		}
		if err := stands("a read of the reply", "inbox"); err != nil {
			return err
		}
		rows, err := alone.tryList(first, "inbox")
		if err != nil {
			return err
		}
		if err := alone.tryDismiss(first, rows[0]); err != nil {
			return err
		}
		if err := stands("a dismissal", "dismissed"); err != nil {
			return err
		}
		if err := alone.tryRestore(second, own); err != nil {
			return err
		}
		return stands("a restore", "inbox")
	}
	var dismissed, refused atomic.Int64
	seed := uint64(time.Now().UnixNano())
''')
one('''			var refused *refusedConversationWrite
			if errors.As(err, &refused) && refused.status == http.StatusConflict {
				return nil
			}
			return err
''','''			var refusal *refusedConversationWrite
			if errors.As(err, &refusal) && refusal.status == http.StatusConflict {
				refused.Add(1)
				return nil
			}
			if err == nil {
				dismissed.Add(1)
			}
			return err
''')
one('''	loads := map[string]*agreementLoad{}
''','''	loads := map[string]*agreementLoad{"the one client of another person": startAgreementLoad(t, markAlone)}
''')
one('''		load.finish(t, who)
	}

	c.requireSameAnswers(t, "after the marks of both builds at once")
''','''		load.finish(t, who)
	}
	t.Logf("%d dismissals of one conversation stood, and %d were refused because it had changed", dismissed.Load(), refused.Load())
	if dismissed.Load() == 0 {
		t.Error("no dismissal of one conversation stood")
	}

	c.requireSameAnswers(t, "after the marks of both builds at once")
''')
open(p,'w').write(s)
