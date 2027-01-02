"""The conflicts of a conversion with another that landed: both lines stay, in the order of their names."""
import re
P = 'packages/envoy/internal/dispatch/'
BLOCK = re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n', re.S)
def union(sort):
    def one(m):
        ours, theirs = m[1], m[2]
        sets = re.compile(r'^func Sets\(\) \[\]\*routing\.Set \{ return \[\]\*routing\.Set\{(.*)\} \}\n$')
        if sets.match(ours):
            return 'func Sets() []*routing.Set {\n\treturn []*routing.Set{' + ', '.join([sets.match(ours)[1], sets.match(theirs)[1]]) + '}\n}\n'
        if not sort: return ours + theirs
        return ''.join(sorted((ours + theirs).splitlines(True)))
    def edit(text):
        text = BLOCK.sub(one, text)
        assert '<<<<<<<' not in text and '>>>>>>>' not in text, 'conflict'
        return text
    return edit
UNION = {P + 'app/BUILD.bazel': union(True), P + 'app/humadoc/BUILD.bazel': union(True), P + 'app/humadoc/sets.go': union(True), P + 'app/modules.go': union(False)}
EDIT = dict(UNION)
