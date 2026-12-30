"""older_table.py : writes v46/older.md, one row for each older build whose text is gone, with the case that catches it in the last play."""
import json,re,sys
G='/legion/scratch/tmp/core62/gaps/v46/'; sys.path.insert(0,G)
import older_builds as O
B={b['id']:b for b in json.load(open(G+'builds.json'))}; gone=json.load(open(G+'older-gone.json'))
caught={}
for m in re.finditer(r"^\[([\w.-]+)\] cases: \d+ pass, fail \[(.*?)\](.*)$",open(G+'search.txt').read(),re.M):
    caught[m[1]]=(re.findall(r"'([^']+)'",m[2]),'panic' in m[3])
def by(i):
    names,p=caught.get(i,([],False))
    return ('`'+names[0]+'`'+(f' and {len(names)-1} more' if len(names)>1 else '')+(', then a panic' if p else '')) if names else ('**none**' if i in caught else 'not played')
out=['# The older builds whose text is gone','',f'{len(gone)} of the older builds for `inbox.go`, `mailbox.go` and `mailcore.go` name a text that my tree no longer has, or put in one that no longer compiles there (`F3`, `v39-18`).','','| Build | What it broke | Answer | Caught by |','| --- | --- | --- | --- |']
n={'new':0,'same':0,'gone':0}
for g in gone:
    i=g['id']; case=g['case'].split('|')[-1].strip()
    if i in O.GONE: n['gone']+=1; out.append(f'| `{i}` | {case} | **The rule is gone.** {O.GONE[i]} | |')
    elif i in O.SAME: n['same']+=1; s,why=O.SAME[i]; out.append(f'| `{i}` | {case} | Same rule as `{s}`: {why} | {by(s)} |')
    else: n['new']+=1; assert i in B,i; out.append(f"| `{i}` | {case} | New text under the same id | {by(i)} |")
out[3:3]=['',f"- **New text, same id:** {n['new']}",f"- **Same rule as another build:** {n['same']}",f"- **The rule is gone:** {n['gone']}"]
open(G+'older.md','w').write('\n'.join(out)+'\n'); print(n,sum(n.values()))
