import difflib,os
W="/legion/scratch/tmp/impl/w-log/"
OUT="/legion/scratch/tmp/impl/login-log/faults4/"
S="packages/envoy/internal/cipher/signinlog/"
N="packages/envoy/internal/cipher/natscallout/"
P=S+"compare.go"
EACH,CODE="TestTheComparisonFindsEachDifference","TestEachExitCode"
faults={
"nats-compare-undecided-counts-as-compared":([("		row.Undecided++\n		c.countUndecided(said)\n","		row.Undecided++\n		c.countUndecided(said)\n		compared = true\n")],[CODE+"/two_are_undecided"]),
"nats-compare-missing-counts-as-the-same":([("		row.NoJudge++\n","		row.Same++\n		compared = true\n")],[EACH+"/only_Cipher_has_a_line",CODE+"/two_of_a_hundred_are_missing",CODE+"/the_judge_missed_nine_of_ten"]),
"nats-compare-ignores-how-long-a-login-lasts":([('		{"lasts_s", max(a.Lasts-b.Lasts, b.Lasts-a.Lasts) <= mostLastsApart},\n','')],[EACH+"/lasts_41_seconds_less",EACH+"/lasts_41_seconds_more"]),
"nats-compare-takes-the-order-of-the-file":([("	lines := [2][]Line{byTime(cipher.Lines), byTime(judge.Lines)}\n","	lines := [2][]Line{slices.Clone(cipher.Lines), slices.Clone(judge.Lines)}\n"),
  ("	from := max(lines[0][0].At, lines[1][0].At) + margin.Milliseconds()\n","	sorted := [2][]Line{byTime(cipher.Lines), byTime(judge.Lines)}\n	from := max(sorted[0][0].At, sorted[1][0].At) + margin.Milliseconds()\n"),
  ("	to := min(lines[0][len(lines[0])-1].At, lines[1][len(lines[1])-1].At) - margin.Milliseconds()\n","	to := min(sorted[0][len(sorted[0])-1].At, sorted[1][len(sorted[1])-1].At) - margin.Milliseconds()\n")],
  ["TestAJudgeThatNeverSeesALinkIsFound/newest_first","TestBothFormsOfALogRead"]),
}
os.makedirs(OUT+N+"testdata/mutants",exist_ok=True)
for name,(changes,fails) in faults.items():
    a=b=open(W+P).read()
    for old,new in changes:
        assert b.count(old)==1,(name,b.count(old),old); b=b.replace(old,new)
    head="# %s: planted once by hand.\n# package: ./internal/cipher/signinlog/\n"%name+"".join("# must fail: %s\n"%f for f in fails)
    open(OUT+N+"testdata/mutants/"+name+".patch","w").write(head+"".join(difflib.unified_diff(a.splitlines(True),b.splitlines(True),"a/"+P,"b/"+P)))
    print(name)
