import sys
H='0a726ed4fda06ea3021e8c40dec52202873da3a6'
s=open('pr-v18.tmpl.md').read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:90]); s=s.replace(a,b)
r("It was red about once in two runs: 156 changed rows in eight repeats, and all of them were the publisher's event of the write before, or that project's row.",
"It was red in one run at `7d203419821c`. In eight repeats that printed what had changed, 156 rows had changed in all, and each was the publisher's event of the write before, or that project's row.")
r("- **Five tests wait for the order that now comes after the save.** None of them found a fault in the program:","- **Five tests wait for what now comes after the save, or for a clock.** None of them found a fault in the program:")
r("  - The boot test of the parent status repair does the same before it compares two starts.","  - The boot test of the parent status repair also waits for them before it compares two starts.")

r("The route has that description and both owner's rules. An architect's close goes through the same save as every other close.",
"The route has that description and both owner's rules. That pull request changes who may close through this route, and lets the close post a comment. The close itself goes through the same save as every other close.")
r("The next holder does them. The orders that a save asks for do not wait: that version publishes them.",
"Until then the projects that are linked to it do not hear that its visibility changed. Nothing is lost: the next holder does those rows. The orders that a save asks for do not wait, because that version publishes them.")
r("where the order is the one of the last event. The newest event is right then, but it names an older revision.",
"where the order is the one of the last event. The newest event is right then, but it names an older revision. So a daemon that read the order in between, while it was another one, keeps that one until the project's order moves again. This can happen only during a rollout.")
r("The reopen takes the lock of the project's order when it opens, and opens the copies of the question after that.",
"The reopen takes the lock of the project's order when it opens, and opens the copies of the question after that. An order of that project comes later too while the reopen holds the lock, since the event of an order is stored under the same lock. It is late and not lost.")
a=s.index("All on the build cluster. This pull request's head is"); b=s.index("**The eight red tests of the daemon**")
new=open('verif19.md').read().rstrip()+"\n\n"
s=s[:a]+new+s[b:]
r("this pull request's head `7d203419821c5b40bfe3324b6a661672d7767c26`","this pull request's head `"+H+"`")
open('pr-v19.md','w').write(s)
print(len(s), s.count('@@'))
