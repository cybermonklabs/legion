import sys,glob,re
d=sys.argv[1]; k=0
for f in sorted(glob.glob(d+'/**/*.log',recursive=True)):
    for i,l in enumerate(open(f,errors='replace')):
        if 'texts waited in the queues' in l and 'raise warning' not in l and '%' not in l:
            print(f.split('/')[-4 if 'postgres' in f else -2],f.split('/')[-1],i,l[:330].rstrip()); k+=1
print('lines',k)
