"""snapshot2.py DIR : writes DIR/box.patch (on fcd26b3522b1) from my tree, with an index of its own."""
import os,shutil,subprocess,sys
T='/legion/scratch/tmp/infra9024-r12.Vz7asB/box'; D=sys.argv[1]; os.makedirs(D,exist_ok=True)
gd=subprocess.run(['git','-C',T,'rev-parse','--absolute-git-dir'],capture_output=True,text=True,check=True).stdout.strip()
ix=D+'/index.tmp'; shutil.copy(gd+'/index',ix); env={**os.environ,'GIT_INDEX_FILE':ix}
subprocess.run(['git','-C',T,'add','-N','packages/envoy/nativeclient/messages.go'],env=env,check=True)
for name,base in (('box.patch','fcd26b3522b1'),):
    d=subprocess.run(['git','-C',T,'diff',base,'--','packages/envoy'],env=env,capture_output=True,text=True,check=True).stdout
    open(f'{D}/{name}','w').write(d); print(name,d.count('\n'),'lines',[l[6:].split('/')[-1] for l in d.split('\n') if l.startswith('+++ ')])
os.remove(ix)
