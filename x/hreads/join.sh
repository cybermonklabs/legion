#!/bin/bash
# join.sh: the three conversions on the group's final tree, each on a branch <name>-join
cd /legion/scratch/tmp/i10462; B=bf7fe22f6826b48be755dd74a7ab063548b27da3; E=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882
EA=$(python3 x/hreads/amend.py clone1 $E $E x/hreads/asofedit.py x/hreads/asofmsg) || exit 1; git -C clone1 update-ref refs/hreads/ea $EA; echo "EA $EA"
MB=$(git -C clone1 merge-base refs/hreads/s304 $EA); T=$(git -C clone1 merge-tree --write-tree --merge-base=$MB $EA refs/hreads/s304); echo "s304 merge $? from $MB"; echo "$T" | sed -n 2,12p
EI=$(git -C clone1 -c user.name=x -c user.email=x@x commit-tree $(echo "$T" | head -1) -p $EA -m "trial base: with INFRA-10469's shared repairs") || exit 1; git -C clone1 update-ref refs/hreads/ei $EI; echo "EI $EI"
echo "=== schema"; bash x/hreads/restack.sh $B $EA $(cat x/hreads/schema.head) x/hreads/schema-join.py x/hreads/m2.txt INFRA-10462/schema-on-huma-join x/hreads/schema-join.head
echo "=== received"; bash x/hreads/restack.sh $B $EA $(cat x/hreads/received.head) x/hreads/received5.py x/hreads/m5.txt INFRA-10462/received-on-huma-join x/hreads/received-join.head
echo "=== index"; O=$(cat x/hreads/index.head); H=$(python3 x/hreads/amend.py clone1 $O $B x/hreads/index5.py x/hreads/m4.txt) || exit 1; echo $H > x/hreads/index.head; bash x/hreads/push.sh $H INFRA-10462/index-on-huma
bash x/hreads/restack.sh $B $EI $H x/hreads/index-join.py x/hreads/m4.txt INFRA-10462/index-on-huma-join x/hreads/index-join.head
