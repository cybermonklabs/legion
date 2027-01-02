import subprocess, sys
src=sys.argv[1]; s=open(src).read()
m={
"kinds are not filtered":('select((.payload.kind? // null | IN("message-refused", "conversations-unsaved")) and\n','select((true) and\n'),
"a refused notice counts":(".status != null and .status >= 200 and .status < 300)]",".status != null)]"),
"a notice sent twice counts twice":("group_by([.to, .key // .at])[] | first |","group_by([.to, .key, .at])[] | first |"),
"only the first issue's messages are read":("$published[][]","$published[0][]"),
"the first sample counts as a refusal":("range(1; $at | length) | select($at[.].requests > $at[. - 1].requests) | $at[. - 1].at","range(0; $at | length) | select($at[.].requests > 0) | $at[.].at"),
"the later sample dates a refusal":("| $at[. - 1].at] | {first","| $at[.].at] | {first"),
"the sentence is not read":("text: (.payload.reason? // .text)}","text}"),
"the architect of the second issue is somebody else":('any($issues[]; . as $one','any($issues[0]; . as $one'),
"agents without a pod count":('.role == "implementer" and .pod != null','.role == "implementer"'),
"every role counts":('select(.role == "implementer" and .pod != null)','select(.pod != null)'),
"no message is fine":("if $r.messages == 0 then","if false then"),
"fewer agents are fine":("if ($r.before | length) != $agents then","if false then"),
"a new start is fine":("if $r.before != $r.after then","if false then"),
"no refusal in 30 seconds is fine":('any($r.brief[]; .first == null)','false'),
"no refusal in 3 minutes is fine":('if any($r.refused[]; .first == null) then','if false then'),
"short refusals are fine":('.last - .first < 120) then','.last - .first < 0) then'),
"being told of 30 seconds is fine":("select(.at < $r.long)","select(false)"),
"others may be told":('($others[] | "the','($others[] | select(false) | "the'),
"nobody told is fine":('if $right == [] then "the \\($owner) was not told" elif','if'),
"two notices are fine":("elif ($right | length) > 1 then","elif false then"),
"late is fine":("+ 120 then","+ 1200 then"),
"a longer name counts":('[.text | scan("[A-Za-z0-9_-]+")] as $words','[.text] as $words'),
"no error is fine":('test("The error of the last save: \\\\S")','test("The error of the last save: ")'),
"the second issue is not read":("(dir=$dir/second issue=$second && \"$@\")","true"),
"the long fault is taken for the brief one":('brief: refused("brief")','brief: refused("long")'),
}
bad=0
for n,(a,b) in m.items():
    if s.count(a)<1: print("NOT THERE",n); bad+=1; continue
    t=s.replace(a,b,1); open("/tmp/mut-save.sh","w").write(t)
    r=subprocess.run(["bash","-c",'set -euo pipefail; unknown() { echo "UNKNOWN $*"; exit 2; }; . /tmp/mut-save.sh; self_test_save'],capture_output=True,text=True)
    if r.returncode==0 and not r.stdout.strip(): print("MISSED",n); bad+=1
print(len(m)-bad,"of",len(m),"caught")
