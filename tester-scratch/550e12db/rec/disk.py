"""disk.py <proof dir>: the disk experiment. Fixed before any number: the disk is the cause if, under load, rounds with NATS's files on the disk lose time or fail and rounds with them in memory do not."""
import glob,re,sys,os,statistics as st
P=sys.argv[1]; ms=lambda s:float(s[:-2]) if s.endswith('ms') else float(s[:-1])*1000
R={}
for f in glob.glob(P+'/*-*-*.txt'):
    m=re.match(r'(quiet|load)-(\d+)-(disk|mem)\.txt$',os.path.basename(f))
    if not m: continue
    s=open(f,errors='replace').read(); t=re.findall(r'T\(1\)=(\S+) T\(50\)=(\S+) T\(200\)=(\S+) T\(200\)-T\(50\)',s)
    R.setdefault((m[1],m[3]),[]).append((int(m[2]),[ms(x) for x in t[-1]] if t else None,bool(re.search(r'^--- FAIL',s,re.M))))
for k in sorted(R,reverse=True):
    v=[x[1] for x in R[k] if x[1]]; a=sorted(x[2] for x in v)
    print(k,'rounds',len(R[k]),'timed',len(v),'FAILED',sum(x[2] for x in R[k]),'| T(200) median %.0f p90 %.0f max %.0f'%(st.median(a),a[-1-len(a)//10],a[-1]),'| T(1) median %.0f max %.0f'%(st.median(x[0] for x in v),max(x[0] for x in v)),'| over 500 ms:',sum(x>500 for x in a))
