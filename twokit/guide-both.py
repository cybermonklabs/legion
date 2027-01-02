import sys
p=sys.argv[1]; s=open(p).read()
a='''**If the new version follows a topic that the old one does not, let the old copy stop first,** as with `Recreate`. While
both run, messages of that topic can be missing, or go to the old version alone. The new version gets a `gap` after them.
'''
assert s.count(a)==1
s=s.replace(a,'''**If the new version adds or leaves out a topic, let the old copy stop first,** as with `Recreate`. While both run, messages
of that topic can be missing, or go to the other copy alone. That also holds after a rollback, when the new version ends
and the old one goes on. The copy that goes on with the topic gets a `gap` after them.
''')
open(p,"w").write(s)
