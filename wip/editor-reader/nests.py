# nests.py <out> : every pair of blocks in an item around a definition, in each place an item can stand, with each follower
import itertools,json,sys
K={"p":"a","ul":"- l","ue":"- [x]: /u","ud":"- [y]: /v","u2":"- l\n- [x]: /u","ol":"1. l","q":"> a","qh":"> # h","ql":"> - l","h":"# h","hr":"***","c":"```\nc\n```","t":"| t |\n| - |","f":"[^f]: n","n":':::callout{#c1 kind="note" title="N"}\na\n:::',"X":"[x]: /u","Y":"[y]: /v"}
def ind(s,a,b): 
    l=s.split("\n"); return "\n".join((a if i==0 else (b if x.strip() else b.rstrip()))+x for i,x in enumerate(l))
PLACE={"plain":lambda s:s,"quote":lambda s:ind(s,"> ","> "),"foot":lambda s:ind(s,"[^g]: ","    "),"footq":lambda s:ind(ind(s,"> ","> "),"[^g]: ","    "),"qfoot":lambda s:ind(ind(s,"[^g]: ","    "),"> ","> "),"item":lambda s:ind(s,"1. ","   ")}
AFTER={"end":"","tight":"\n- z","loose":"\n\n- z","para":"\n\nz","list":"\n* z","quote":"\n> z","lquote":"\n\n> z"}
n=0
with open(sys.argv[1],"w") as f:
    for a,b in itertools.product(K,K):
        if not ({a,b}&{"X","Y","ue","ud","u2"}): continue
        for sep,(pn,p),(an,t) in itertools.product(("\n","\n\n"),PLACE.items(),AFTER.items()):
            md=p(ind(K[a]+sep+K[b],"- ","  ")+t)+"\n\n[x]"
            f.write(json.dumps({"id":f"{a}.{b}.{len(sep)}.{pn}.{an}","md":md})+"\n"); n+=1
print(n)
