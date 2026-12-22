#!/usr/bin/env bash
# Live proof that the Claude Code bridge's delivery journal, and the Claude Code plugin's save of a
# handed turn record, survive a power loss. Needs Linux on x86-64, go, curl, sha256sum, dpkg-deb,
# dpkg-query, ldd, xz, gzip, getent, timeout and an absolute, writable TMPDIR; the launcher-restore
# case also needs LEGION_TEST_PG_DSN naming a PostgreSQL server over TCP, and the handed-save case
# python3 with PyYAML, tar, HTTPS to registry.npmjs.org and the checkout's node_modules. It boots a
# pinned Debian kernel under QEMU without KVM, so it needs no privilege, and it runs the daemon's
# test binary and the plugin's compiled save inside that kernel.
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/guest-power-loss.sh [--cases <case>[,<case>...]]\n'; }
refuse() { printf 'guest-power-loss: %s\n' "$1" >&2; exit 2; }

all_cases=take-boundary,answer-observed,create-or-replace,launcher-restore,handed-save
cases=$all_cases
if [[ $# == 1 && $1 == --help ]]; then usage; exit 0; fi
if [[ $# == 2 && $1 == --cases && -n $2 ]]; then
  cases=$2
elif [[ $# != 0 ]]; then
  usage >&2
  exit 2
fi
IFS=, read -r -a wanted <<<"$cases"
for c in "${wanted[@]}"; do
  [[ ,$all_cases, == *",$c,"* ]] || refuse "no case $c; the cases are $all_cases"
done

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'Linux on x86-64 is required'
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
tools=(go curl sha256sum dpkg-deb dpkg-query ldd xz gzip getent timeout)
# .github/scripts/ci-tools.sh, which fetches the handed-save case's Bun, reads its manifest with
# python3 and its package with tar.
if [[ ,$cases, == *,handed-save,* ]]; then tools+=(python3 tar); fi
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

# The guest reaches the server only through QEMU's forward of 10.0.2.100:5432, so the DSN it gets
# names that address; the password stays out of every log line.
guest_dsn=
if [[ ,$cases, == *,launcher-restore,* ]]; then
  dsn_form='^(postgres(ql)?://[^@/]*@)([^:/?@]+)(:([0-9]+))?(/.*)?$'
  [[ ${LEGION_TEST_PG_DSN:-} =~ $dsn_form ]] ||
    refuse 'launcher-restore needs LEGION_TEST_PG_DSN as postgres://<user>:<password>@<host>[:<port>]/<database>'
  # The parts dsn_form matched, read by expansion rather than from BASH_REMATCH, which
  # lib/start-settings.test.ts's scan of every start cannot read: what precedes the first @, the
  # host, the port, and the path from the first / after the host.
  dsn_rest=${LEGION_TEST_PG_DSN#*@}
  dsn_host=${dsn_rest%%[:/]*}
  dsn_tail=${dsn_rest#"$dsn_host"}
  dsn_port=${dsn_tail%%/*}
  dsn_path=${dsn_tail#"$dsn_port"}
  pg_host=$(getent ahostsv4 "$dsn_host" | awk 'NR == 1 {print $1}')
  [[ -n $pg_host ]] || refuse "the host of LEGION_TEST_PG_DSN, $dsn_host, has no IPv4 address"
  pg_port=${dsn_port#:}
  pg_port=${pg_port:-5432}
  guest_dsn=${LEGION_TEST_PG_DSN%%@*}@10.0.2.100:5432$dsn_path
fi

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
pins=$root/scripts/e2e/guest-power-loss.pins
snapshot=https://snapshot.debian.org/archive/debian/20261201T000000Z
work=$(mktemp -d "${TMPDIR%/}/guest-power-loss.XXXXXXXX")
printf 'guest-power-loss: work directory %s\n' "$work"
x=$work/x
mkdir -p "$work/debs" "$x"

printf '== fetch: the pinned packages the image lacks\n'
while read -r name version path sha _; do
  [[ -z $name || $name == \#* ]] && continue
  # shellcheck disable=SC2016 # dpkg-query's own format fields
  if [[ $(dpkg-query -W -f='${db:Status-Status}' "$name" 2>/dev/null) == installed ]]; then
    # shellcheck disable=SC2016
    printf 'image has %s %s (pin %s)\n' "$name" "$(dpkg-query -W -f='${Version}' "$name")" "$version"
    continue
  fi
  curl -sfL --retry 5 --retry-delay 3 -o "$work/debs/$name.deb" "$snapshot/$path" || refuse "fetching $name failed"
  printf '%s  %s\n' "$sha" "$work/debs/$name.deb" | sha256sum -c --quiet - || refuse "$name does not match its pinned sha256"
  printf 'fetched %s %s sha256=%s\n' "$name" "$version" "$sha"
  dpkg-deb -x "$work/debs/$name.deb" "$x"
done <"$pins"

# pinned is the path of a pinned package's file: the fetched copy, else the image's own.
pinned() {
  local p
  for p in "$x$1" "$1"; do
    if [[ -e $p ]]; then
      printf '%s\n' "$p"
      return
    fi
  done
  refuse "$1 is in neither a fetched package nor the image"
}
libs=$x/usr/lib/x86_64-linux-gnu:$x/lib/x86_64-linux-gnu
qemu=$(pinned /usr/bin/qemu-system-x86_64)
mke2fs=$(pinned /usr/sbin/mke2fs)
cpio=$(pinned /usr/bin/cpio)
busybox=$(pinned /usr/bin/busybox)
dmsetup=$(pinned /usr/sbin/dmsetup)
e2fsck=$(pinned /usr/sbin/e2fsck)
qemu_data=$(pinned /usr/share/qemu)
seabios=$(pinned /usr/share/seabios)
kernel=$(awk '$1 ~ /^linux-image-/ {sub(/^linux-image-/, "", $1); print $1}' "$pins")
modules=$x/usr/lib/modules/$kernel/kernel
[[ -f $x/boot/vmlinuz-$kernel && -d $modules ]] || refuse "the pinned kernel $kernel was not fetched"
printf '== qemu: %s\n' "$(LD_LIBRARY_PATH=$libs "$qemu" --version | head -1)"
if LD_LIBRARY_PATH=$libs ldd "$qemu" | grep 'not found'; then refuse 'qemu lacks a library'; fi

printf '== initramfs\n'
r=$work/root
mkdir -p "$r"/{bin,sbin,lib/modules,lib64,lib/x86_64-linux-gnu,proc,sys,dev,mnt,tmp,evidence}
cp "$busybox" "$r/bin/busybox"
cp "$dmsetup" "$r/sbin/dmsetup"
cp "$e2fsck" "$r/sbin/e2fsck"
for m in drivers/block/virtio_blk drivers/md/dm-mod drivers/md/dm-flakey net/core/failover drivers/net/net_failover drivers/net/virtio_net; do
  xz -dc "$modules/$m.ko.xz" >"$r/lib/modules/$(basename "$m").ko"
done
loaded=("$r/sbin/dmsetup" "$r/sbin/e2fsck")
if [[ ,$cases, == *,handed-save,* ]]; then
  # bun build --compile puts the Bun that runs it into the binary it writes, so the guest runs the
  # bun-linux-x64 row's binary, which ci-tools.sh holds to that row's digest.
  (
    # shellcheck source=/dev/null # the checkout's own copy
    . "$root/.github/scripts/ci-tools.sh"
    ci_tools_fetch_fallback bun-linux-x64 "$work/bun"
  ) || refuse 'the bun-linux-x64 row of .github/ci-tools.yaml was not fetched'
  chmod +x "$work/bun"
  bun_pin=$(tr -d '[:space:]' <"$root/.bun-version")
  [[ $("$work/bun" --version) == "$bun_pin" ]] || refuse "the bun-linux-x64 row is not at .bun-version $bun_pin"
  (cd "$root" && "$work/bun" build --compile scripts/e2e/guest-power-loss/handed-save.ts --outfile "$r/handed-save") \
    >"$work/build-handed-save.log" 2>&1 || refuse "the handed-save driver did not build; see $work/build-handed-save.log"
  printf 'handed-save driver sha256 %s, its Bun %s\n' "$(sha256sum "$r/handed-save" | cut -d' ' -f1)" "$(BUN_BE_BUN=1 "$r/handed-save" --revision)"
  loaded+=("$r/handed-save")
fi
LD_LIBRARY_PATH=$libs ldd "${loaded[@]}" | awk '/=> \// {print $3} /^\t\/lib64\// {print $1}' | sort -u | while read -r lib; do
  case $lib in
    /lib64/*) cp -L "$lib" "$r/lib64/" ;;
    *) cp -L "$lib" "$r/lib/x86_64-linux-gnu/" ;;
  esac
done
(cd "$root/packages/daemon" && CGO_ENABLED=0 go test -c -o "$r/claudebridge.test" ./internal/claudebridge)
# go test runs a test binary in its package's directory, and the bridge's fake Claude Code reads
# the package's testdata from there.
mkdir -p "$r/claudebridge"
cp -r "$root/packages/daemon/internal/claudebridge/testdata" "$r/claudebridge/"
printf 'test binary sha256 %s, built at %s\n' "$(sha256sum "$r/claudebridge.test" | cut -d' ' -f1)" "$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)"
if [[ -n $guest_dsn ]]; then printf '%s\n' "$guest_dsn" >"$r/pg-dsn"; fi
printf '%s\n' "${wanted[*]}" >"$r/cases"

cat >"$r/init" <<'INIT'
#!/bin/busybox sh
/bin/busybox --install -s /bin
export PATH=/bin:/sbin LD_LIBRARY_PATH=/lib/x86_64-linux-gnu
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t devtmpfs dev /dev
for m in virtio_blk dm-mod dm-flakey failover net_failover virtio_net; do
  insmod /lib/modules/$m.ko || echo "GUEST: insmod $m failed"
done
i=0
while [ ! -b /dev/vda ] && [ $i -lt 30 ]; do sleep 1; i=$((i + 1)); done
sh /cases.sh
echo "GUEST: END"
poweroff -f
INIT
chmod +x "$r/init"

cat >"$r/cases.sh" <<'CASES'
# Only an fsync puts a write on the device before the cut: no periodic writeback, and the file
# system keeps no journal of its own, so a rename reaches the device only through its directory's
# fsync and never with another file's.
echo 0 >/proc/sys/vm/dirty_writeback_centisecs
echo 360000 >/proc/sys/vm/dirty_expire_centisecs
size=$(cat /sys/block/vda/size)
dm="dmsetup --noudevsync"
up="0 $size flakey /dev/vda 0 180 0"
drop="0 $size flakey /dev/vda 0 0 180 1 drop_writes"
$dm create flakey --table "$up" || { echo "GUEST: dmsetup create failed"; exit 1; }
$dm mknodes
fl=/dev/mapper/flakey
[ -b $fl ] || fl=/dev/dm-0
load() { $dm suspend --nolockfs flakey && $dm load flakey --table "$1" && $dm resume flakey; }
# The power loss: the device drops every write from here on, the unmount writes the page cache to
# nowhere, and the remount reads only what reached the device before. A file system with no journal
# of its own is checked before that remount, as a machine checks it at boot after a crash: its
# bitmaps reach the device with no fsync, and the check's own writes would trip on stale ones.
powerloss() {
  load "$drop" || return 1
  i=0
  until umount /mnt; do
    [ $i -lt 30 ] || return 1
    sleep 1
    i=$((i + 1))
  done
  load "$up" && echo 3 >/proc/sys/vm/drop_caches || return 1
  e2fsck -fy $fl >/tmp/e2fsck.log 2>&1
  checked=$?
  sed "s/^/GUEST: e2fsck: /" /tmp/e2fsck.log
  echo "GUEST: e2fsck exit $checked"
  [ $checked -lt 4 ] && mount -t ext4 $fl /mnt
}
mount -t ext4 $fl /mnt || { echo "GUEST: mount failed"; exit 1; }
echo "GUEST: $(grep ' /mnt ' /proc/mounts) on $($dm table flakey)"
ip link set lo up
if [ -e /sys/class/net/eth0 ]; then
  ip link set eth0 up && ip addr add 10.0.2.15/24 dev eth0
fi
[ -f /pg-dsn ] && LEGION_TEST_PG_DSN=$(cat /pg-dsn) && export LEGION_TEST_PG_DSN
test='^TestTheDeliveryJournalSurvivesLossOfUnsyncedWritesAndLauncherRestore$'
cd /claudebridge

run_case() {
  c=$1
  d=/mnt/$c
  if [ $c = handed-save ]; then
    write=/handed-save check=/handed-save
  else
    write="/claudebridge.test -test.run $test -test.v -test.timeout 30m"
    check="/claudebridge.test -test.run $test -test.v -test.timeout 10m"
  fi
  mkdir -p $d/tmp && sync
  export LEGION_GUEST_EVIDENCE=/evidence LEGION_GUEST_DISK=$d TMPDIR=$d/tmp HOME=/tmp
  LEGION_GUEST_POWER_LOSS="$c write" setsid $write >/evidence/$c-write.log 2>&1 &
  pid=$!
  i=0
  until grep -q "^GUEST-POWER-LOSS READY $c\$" /evidence/$c-write.log; do
    if ! kill -0 $pid 2>/dev/null || [ $i -ge 300 ]; then
      kill -9 -$pid 2>/dev/null || kill -9 $pid 2>/dev/null
      wait $pid
      sed "s/^/GUEST: $c write: /" /evidence/$c-write.log
      echo "GUEST-RESULT $c FAIL: the write phase never reached its cut"
      return
    fi
    sleep 1
    i=$((i + 1))
  done
  kill -9 -$pid 2>/dev/null || kill -9 $pid
  wait $pid
  sed "s/^/GUEST: $c write: /" /evidence/$c-write.log
  powerloss || { echo "GUEST-RESULT $c FAIL: the power loss failed"; return; }
  # A launcher restore starts in a new pod, whose disk holds nothing of the old one.
  [ $c = launcher-restore ] && rm -rf $d/config
  verdict=PASS
  LEGION_GUEST_POWER_LOSS="$c check" $check >/evidence/$c-check.log 2>&1 || verdict=FAIL
  sed "s/^/GUEST: $c check: /" /evidence/$c-check.log
  echo "GUEST-RESULT $c $verdict"
}
for c in $(cat /cases); do run_case $c; done
CASES

(cd "$r" && find . | "$cpio" -o -H newc --quiet | gzip -1 >"$work/initrd.gz")
truncate -s 1G "$work/disk.img"
LD_LIBRARY_PATH=$libs "$mke2fs" -q -t ext4 -O ^has_journal -F "$work/disk.img"

network=()
if [[ -n $guest_dsn ]]; then
  # restrict=on leaves the guest no route but this forward, which spawns one nc per connection.
  # shellcheck disable=SC2054 # the commas separate QEMU's suboptions of one -netdev or -device argument
  network=(-netdev "user,id=net0,restrict=on,guestfwd=tcp:10.0.2.100:5432-cmd:$busybox nc $pg_host $pg_port"
    -device virtio-net-pci,netdev=net0,romfile=)
fi

printf '== boot %s under QEMU (TCG)\n' "$kernel"
started=$(date +%s)
set +e
LD_LIBRARY_PATH=$libs timeout 3000 "$qemu" -accel tcg -machine q35 -cpu max -smp 4 -m 2048 \
  -nodefaults -no-user-config -display none -serial stdio -no-reboot \
  -L "$qemu_data" -L "$seabios" \
  -kernel "$x/boot/vmlinuz-$kernel" -initrd "$work/initrd.gz" \
  -append "console=ttyS0 panic=-1 rdinit=/init loglevel=4" \
  -drive "file=$work/disk.img,format=raw,if=virtio,cache=writeback" \
  "${network[@]}" </dev/null 2>&1 | tee "$work/guest.log"
code=${PIPESTATUS[0]}
set -e
printf '== qemu exit %s after %ss\n' "$code" "$(($(date +%s) - started))"

failed=0
for c in "${wanted[@]}"; do
  verdict=$(tr -d '\r' <"$work/guest.log" | grep -a "^GUEST-RESULT $c " | tail -1 | cut -d' ' -f3-)
  printf '%s %s\n' "${verdict:-FAIL: the guest gave no verdict}" "$c"
  [[ $verdict == PASS ]] || failed=1
done
exit "$failed"
