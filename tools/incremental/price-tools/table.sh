set -u
P=lspt
export CARGO_TARGET_DIR=/tmp/t-$P
O=/tmp/$P; rm -rf $O; mkdir -p $O/after $O/before
echo "$P: load $(cut -d' ' -f1-3 /proc/loadavg); processes $(ls -d /proc/[0-9]* | wc -l); kernel $(uname -r); $(nproc) processors"
(cd lean && bash build.sh "$TC" programs/lakeside.lean >$O/lk.log 2>&1; echo "lakeside built with $?"; cp .lake/build/bin/lakeside $O/)
(cd lean && cargo build -j16 --release --bin leanplug >$O/ba.log 2>&1; echo "after built with $?"; grep -E "^error" -A10 $O/ba.log | head -40; cp $CARGO_TARGET_DIR/release/leanplug $O/after/)
cp price-before/observer/src/*.rs observer/src/
(cd lean && cargo build -j16 --release --bin leanplug >$O/bb.log 2>&1; echo "before built with $?"; grep -E "^error" -A10 $O/bb.log | head -40; cp $CARGO_TARGET_DIR/release/leanplug $O/before/)
cmp -s $O/after/leanplug $O/before/leanplug && echo "WRONG: the two programs are the same"
echo "load before the runs: $(cut -d' ' -f1-3 /proc/loadavg)"
timeout 3000 python3 price-before/drive.py $O/w "$TC" $O/lakeside $O/after/leanplug $O/before/leanplug lean/test/native 12; echo "drive ended with $?"
echo "load after: $(cut -d' ' -f1-3 /proc/loadavg)"
