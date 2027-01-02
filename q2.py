import sys, os
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
H = open(S + '/q.head').read().strip(); FT = D + 'pmdoc/find_test.go'
b = sub(show(H, FT), [
 ('Parse("Other words.\\n\\nfoo\\\\_bar stays.\\n")', 'Parse("foo is a word.\\n\\nfoo\\\\_bar stays.\\n")'),
 ('[]string{"foo_bar stays.", "Other words."}', '[]string{"foo_bar stays.", "foo is a word."}'),
])
c = commit(H, {FT: b}, '''test(dispatch): the nearest blocks of a missing quote tell its two readings apart

Both readings of the quote named the same block first, so the test passed
without the change that it is about.''')
open(S + '/q.head', 'w').write(c); print(c); print(git('diff', H, c).decode())
