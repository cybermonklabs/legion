import sys
for f in sys.argv[1:]:
    L=open('join50/in/%s.in'%f).read().split('\n'); i=0
    while i<len(L):
        if L[i].startswith('<<<<<<< '):
            j=i
            while not L[j].startswith('>>>>>>> '): j+=1
            print('#### %s:%d'%(f,i+1)); print('\n'.join(l[:230] for l in L[max(0,i-4):j+4])); i=j
        i+=1
