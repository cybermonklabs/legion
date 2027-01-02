import sys,subprocess,re,os
import imageio_ffmpeg
from PIL import Image
mp4,vtt,out=sys.argv[1:4]; ff=imageio_ffmpeg.get_ffmpeg_exe(); cols=int(sys.argv[4]) if len(sys.argv)>4 else 3
def sec(t): h,m,s=t.split(":"); return int(h)*3600+int(m)*60+float(s)
T=[(sec(a),sec(b)) for a,b in re.findall(r"(\S+) --> (\S+)",open(vtt).read())]
ims=[]
for i,(a,b) in enumerate(T):
    p=f"{out}.{i}.png"; t=a+(b-a)*0.75
    subprocess.run([ff,"-v","error","-ss",str(t),"-i",mp4,"-frames:v","1","-vf","scale=640:-1","-y",p],check=True); ims.append(Image.open(p).convert("RGB"))
w,h=ims[0].size; rows=(len(ims)+cols-1)//cols
S=Image.new("RGB",(cols*(w+8),rows*(h+8)),"red")
for i,im in enumerate(ims): S.paste(im,((i%cols)*(w+8),(i//cols)*(h+8)))
S.save(out); print(S.size,len(ims))
for i in range(len(ims)): os.remove(f"{out}.{i}.png")
