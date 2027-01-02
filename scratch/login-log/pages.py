"""pages.py LOG DIR: the pages that the scratch test printed into LOG, as files of DIR"""
import base64,gzip,os,re,sys
log,out=sys.argv[1:]
os.makedirs(out,exist_ok=True)
for name,text in re.findall(r"^PAGE-BEGIN ([\w.-]+)\n(.*?)^PAGE-END$",open(log,errors="replace").read(),re.M|re.S):
    page=gzip.decompress(base64.b64decode("".join(l for l in text.split("\n") if re.fullmatch(r"[A-Za-z0-9+/=]+",l))))
    open(os.path.join(out,name),"wb").write(page); print(name,len(page))
