# yr.sh <Y2|Y3>: y.sh, tried again only while no Job was created
for i in 1 2 3 4; do bash /legion/scratch/tmp/w2/y.sh $1; grep -qE 'job builds/|placed the Job' /legion/scratch/tmp/rq/$1.out && exit 0; echo "== try $i made no Job"; sleep 20; done; exit 1
