import sys
kit=sys.argv[1]
def edit(p,*pairs):
    s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    open(p,"w").write(s)
def between(p,a,b,new):
    s=open(p).read(); assert s.count(a)==1 and s.count(b)==1,(p,a,b)
    i,j=s.index(a),s.index(b); assert i<j
    open(p,"w").write(s[:i]+new+s[j:])
F="packages/envoy/cmd/envoy-follow/follow/"
between(F+"follow.go","// Each time a topic of its own comes onto the list,","// One copy of a program does the work at a time",'''// Each time a topic of its own comes onto the list, the program gets a gap after it: what was sent on the topic before
// did not come, also while another copy of the program had taken the topic off. Where Envoy has no list of the program
// and asks for the whole one, as at the first start, it brings that gap itself.
//
// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the list
// last changed, which Envoy's word on the last handled message shows. For that a handled message has to prove that the
// gap of its list was taken: a message waits until the command knows the list under which it came. It also waits while
// the list holds a topic of another copy. That copy can come back until then, find its topic on the list, and never
// learn of a message that this one has confirmed. A gap passes the messages that wait, since the library says nothing
// new of the list until the program has taken the gap.
//
''')
edit("packages/envoy/ARCHITECTURE.md",('''  That gap is kept nowhere: a command that ends before the program has taken it hands it on no more.
  Where the read service asks for the whole list, as at a program's first start, it owes the program a gap itself, and the command adds none.
  A message of a topic that is not the command's own waits until the list has lost that topic, so that the version that follows it finds it gone and brings its gap.
''','''  Where the read service asks for the whole list, as at a program's first start, it owes the program that gap itself, and the command adds none.
  The command keeps the gap nowhere: a start brings it again where the program has handled no message since the list last changed.
  So it hands on no message before it knows the list under which the message came, and none while the list holds a topic of another copy: a handled message proves that its list's gap was taken, and a copy that comes back finds its topic gone or its mail untouched.
'''))
G="docs/site/src/content/docs/dispatch/follow-from-a-program.md"
edit(G,('''- each time a topic comes onto the program's list, for example with a new version that follows one more
''','''- each time a topic comes onto the program's list, for example with a new version that follows one more
- again at a start, if the program has handled no message since its list last changed
'''))
between(G,"Two gaps are not told:\n","## What it can follow",'''One gap is not told: where a project was private for a time and is public again, the messages of that time do not come. If
a topic names that project, start the command again.

''')
p="packages/envoy/.changes/unreleased/INFRA-9590-envoy-follow-gap-for-a-topic-Added-20270102-090000.yaml"
s=open(p).read(); i,j=s.index("  `envoy-follow` hands"),s.index("time:")
open(p,"w").write(s[:i]+'''  `envoy-follow` hands its program a `gap` each time a topic comes onto the program's list, for example with a new version that follows one more topic. What was sent on that topic before did not come, so the program looks once at what it watches. If the command ends before the program has taken the `gap`, the next start brings it again. An older copy that goes on first takes the newer one's topics off the list, and hands on messages only then.
'''+s[j:])
b=kit+"/gap-body.md"
between(b,"- **An older copy leaves","- **If Envoy keeps a topic",'''- **A `gap` that the program has not taken comes again at the next start,** also after a hard kill. A start brings it whenever the program has handled no message since its list last changed. Envoy's read service already says what was handled last, and the library now passes on that message's number too.
- **The list comes before the messages.** The command hands on no message while the list holds a topic of another copy, or while the message came under a newer list than the one it knows. So no message reaches a program before the `gap` of its list, and an older copy takes nothing from the newer one.
''')
between(b,"**Limit:**","**Proven by:**",'''**Cost:** a program that is started again before it has handled any message of its new list gets one `gap` more at each such start. After a change of its topics, its messages wait until Envoy has answered that change.

''')
edit(b,("- **The guide** says when a `gap` comes, tells the operator to let the old copy stop first, and names the limit below.","- **The guide** says when a `gap` comes, and tells the operator to let the old copy stop first."))
