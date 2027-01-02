"""r24.py <head>: answers the threads of review 6589275251 and resolves them."""
import json, os, subprocess, sys
H = sys.argv[1]; s = H[:10]
R = {
5121713977: f'Repaired in {s}: lines without `]:` and lines with it are tried in turn, so your text is found at its second try under the definition. The row "a first line that names a link, over many lines" in `place_test.go` fails at `053fd35fd1`. The text of the pull request and the comment of `Place` now say what the limit leaves out.',
5121713979: f'Repaired in {s}: where the text starts with a mark, the first line with words after it is a start of its own, and the first try stays as it was. Six rows in `place_test.go` hold the mark alone, over a definition, before words, before a definition, and with no block at all. Those with the mark alone fail at `053fd35fd1`.',
5121713984: f'Repaired in {s}: `itemWindowText` reads the digest of the indexed text with the body, and another digest marks the item as owed without asking `Place`. `TestATextThatNoIndexReadIsOwedItsBlocks` holds your example and fails at `053fd35fd1`.',
5121713987: f'Done in {s}: `itemblocks.BlocksAsStored` answers `([]Block, bool)`, and only `blocksOf` divides again. In this pull request a text at the limit does not go round: the Go parser divides it at the index, and `Place` finds those blocks at its first try. It would go round once the codec divides, so the next branch (`small-texts-checks`) gives the writer of the windows the codec and divides such a text there too.',
5121713990: f'Done in {s}: `BlocksAsStored` builds the list of the current blocks first and reads types and hashes from it.',
5121713991: f'Done in {s}: the comment says that `Place` parses no Markdown but looks at `[` and `]:`, that only blank lines stand between two blocks, and that a definition after a block is in the text of that block.',
5121713994: 'I keep the search. Where the redacted text is not in the body that is shown, it answers "not indexed", and a computed offset would point at a wrong place without a word.',
}
def gh(*a, **k): return subprocess.run(['legion', 'gh', 'api', *a], capture_output=True, text=True, cwd='/legion/repos/github.com/cybermonklabs/legion', **k)
q = 'query{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:22224){reviewThreads(first:50){nodes{id isResolved comments(first:1){nodes{databaseId}}}}}}}'
ts = json.loads(gh('graphql', '-f', 'query=' + q).stdout)['data']['repository']['pullRequest']['reviewThreads']['nodes']
for t in ts:
    c = t['comments']['nodes'][0]['databaseId']
    if c not in R or t['isResolved']: continue
    a = gh(f'repos/cybermonklabs/legion/pulls/22224/comments/{c}/replies', '-X', 'POST', '-f', 'body=' + R[c], '--jq', '.id')
    b = gh('graphql', '-f', 'query=mutation{resolveReviewThread(input:{threadId:"%s"}){thread{isResolved}}}' % t['id'], '--jq', '.data.resolveReviewThread.thread.isResolved')
    print(c, a.stdout.strip(), b.stdout.strip(), (a.stderr + b.stderr)[:200])
