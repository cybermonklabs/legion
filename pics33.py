import glob,os,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
base=sys.argv[1]; env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"p33.index")
def git(*a,inp=None): return subprocess.run(["git",*a],env=env,input=inp,capture_output=True,check=True).stdout
D=open(R+"vis31.dir").read().strip()+"/x/ordinary/testlogs/packages/dispatch/e2e_visual/test.outputs/test-results/"
S="packages/dispatch/e2e/__screenshots__/"
git("read-tree",base)
for pat,dst,name in (("*-visual","visual","inbox-light"),("*-visual","visual","inbox-dark"),("*visual-phone","visual-phone","inbox-light")):
    d,=glob.glob(D+pat); p=f"{S}{dst}/{name}.png"; new=open(f"{d}/{name}-actual.png","rb").read(); old=open(f"{d}/{name}-expected.png","rb").read()
    assert git("show",f"{base}:{p}")==old,p
    b=git("hash-object","-w","--stdin",inp=new).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
M="test(dispatch): three pictures of the Inbox show main's new row with our words (INFRA-10508)\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",base,"-m",M).decode().strip()); os.remove(R+"p33.index")
