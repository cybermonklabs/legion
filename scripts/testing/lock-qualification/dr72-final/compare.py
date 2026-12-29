import difflib,hashlib,pathlib,sys
here=pathlib.Path(__file__).resolve().parent
changed=[];bad=[]
for line in (here/'files.sha256').read_text().splitlines():
 digest,name=line.split('  ',1);path=pathlib.Path(name);expected=(here/'expected'/name).read_bytes()
 if hashlib.sha256(expected).hexdigest()!=digest:bad.append('corrupt delivered reference: '+name);continue
 if not path.exists():bad.append('missing composed file: '+name);continue
 actual=path.read_bytes()
 if actual==expected:print('DELIVERED FILE MATCH:',name);continue
 changed.append(name);print('DELIVERED FILE DIFFERS:',name)
 print(''.join(difflib.unified_diff(expected.decode().splitlines(True),actual.decode().splitlines(True),fromfile='delivered/'+name,tofile='composed/'+name)))
print('delivered files compared: %d; differing: %d'%(len((here/'files.sha256').read_text().splitlines()),len(changed)))
for message in bad:print(message)
(here/'composition-differences.txt').write_text('\n'.join(changed)+'\n' if changed else '')
sys.exit(bool(bad))
