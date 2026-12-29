import json, pathlib, re, subprocess
root=pathlib.Path(subprocess.check_output(["git","rev-parse","--show-toplevel"],text=True).strip())
package=root/"packages/envoy"
out=pathlib.Path("/work/out/row-integrated"); out.mkdir(parents=True,exist_ok=True)
failures=[]
def command(name,args):
    result=subprocess.run(args,cwd=package,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    (out/(name+".log")).write_text(result.stdout)
    print("COMMAND",name," ".join(args),flush=True); print(result.stdout,flush=True)
    return result
def test(name,path,pattern,required,race=False):
    result=command(name,["go","test",*(["-race"] if race else []),"-json","-tags","testhooks","-count=1","-timeout=900s",path,"-run",pattern])
    events=[]
    for line in result.stdout.splitlines():
        try: events.append(json.loads(line))
        except json.JSONDecodeError: pass
    runs={e["Test"] for e in events if e.get("Action")=="run" and e.get("Test")}
    passes={e["Test"] for e in events if e.get("Action")=="pass" and e.get("Test")}
    bad=[e for e in events if e.get("Action") in {"fail","skip"}]
    tops={n for n in runs if "/" not in n}
    wanted=set(required)
    ok=result.returncode==0 and not bad and runs==passes and wanted<=tops and bool(runs)
    summary={"name":name,"exit":result.returncode,"tops":sorted(tops),"events":len(runs),"missing":sorted(wanted-tops),"bad":bad[:5],"accepted":ok}
    (out/(name+".summary.json")).write_text(json.dumps(summary,indent=2)+"\n")
    print("SUMMARY",json.dumps(summary,sort_keys=True),flush=True)
    if not ok: failures.append(name)
paths=["internal/dispatch/pmdoc/table_rows_test.go"]
formatted=command("format",["gofmt","-d",*paths])
if formatted.returncode or formatted.stdout: failures.append("format")
for name,paths in [("vet-tagged",["./internal/dispatch/pmdoc","./internal/dispatch/pmdoc/pmdoctest","./internal/dispatch/docs","./internal/dispatch/api"]),("vet-untagged",["./internal/dispatch/docs"])]:
    args=["go","vet",*(["-tags","testhooks"] if name=="vet-tagged" else []),*paths]
    if command(name,args).returncode: failures.append(name)
newpm={"TestARowPutInAgainWithOtherIDsCountsAsChanged"}
test("row-id-regression","./internal/dispatch/pmdoc","^("+"|".join(sorted(newpm))+")$",newpm)
docs={"TestAnEditKeepsTheOffsetsOfAWholeRender","TestASpliceDeclinesAfterASchemaInstall","TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce","TestAWriteThatComputesPastTheIdleLimitKeepsItsSession","TestApplyOperationRefusesCodeWithAPipeAfterABackslashInATableCell","TestARowInsertThatReadsBackOtherwiseIsRefused","TestReplacementBrokePassesAPanicOnAsAnError","TestUploadRenderOnceCountsTheRendersOfAnUpload","TestAnEditParsesTheSameMarkdownOnce","TestAColdWriteLoadsNoRoom","TestColdWritesSettledOneAfterAnotherLoadTheDocumentOnce","TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits","TestTheClonedForkMatchesTheReadPointsForkAcrossTheCorpus","TestAClonedForkAndItsRoomAreIndependent","TestEveryForkLeavesTheWriteAuthoringUnderItsForksClientID","TestAPanickedWriteLeavesNoForkForTheTransactionsLaterWrites"}
older_line=pathlib.Path(__file__).with_name("older-pattern.txt").read_text().strip()
pattern="^("+"|".join(sorted(docs))+"|"+older_line+")$"
test("docs-integrated","./internal/dispatch/docs",pattern,docs,race=True)
api={"TestOneCellCostsTheSameInALongTable","TestTheRigFindsTheSpanOfAnEdit"}
test("api-integrated","./internal/dispatch/api","^("+"|".join(sorted(api))+")$",api)
print("ROW INTEGRATION failures="+repr(failures),flush=True)
raise SystemExit(bool(failures))
