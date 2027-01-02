#!/bin/sh
# usage: pod.sh CONTAINER_DIR WORKING_DIR COMMAND...
#   The first process of a container. It runs as root of a user namespace of its own, with mount and
#   process namespaces, and becomes the container's command as user 1000.
#   CONTAINER_DIR/mounts has one line for each mount: source, path, ro or rw, with tabs between.
set -eu
export LIBMOUNT_FORCE_MOUNT2=always
dir=$1
root=$dir/root
tab=$(printf '\t')
mkdir -p "$dir/work" "$root" "$dir/upper/.node" "$dir/upper/dev" "$dir/upper/proc" "$dir/upper/sys" "$dir/upper/tmp"
chmod 1777 "$dir/upper/tmp"
while IFS=$tab read -r source path _; do
  path=$dir/upper$(realpath -m "$path")
  if [ -d "$source" ]; then mkdir -p "$path"; else mkdir -p "${path%/*}" && : >"$path"; fi
done <"$dir/mounts"
mount -t overlay overlay -o "lowerdir=/,upperdir=$dir/upper,workdir=$dir/work" "$root"
cd "$root"
/usr/sbin/pivot_root . .node
cd /
mount --rbind /.node/dev /dev
mount --rbind /.node/sys /sys
mount -t proc proc /proc
while IFS=$tab read -r source path how; do
  if [ -d "/.node$source" ]; then mkdir -p "$path"; elif [ ! -e "$path" ]; then mkdir -p "${path%/*}" && : >"$path"; fi
  mount --bind "/.node$source" "$path"
  [ "$how" = rw ] || mount -o remount,bind,ro "$path"
done <"/.node$dir/mounts"
sleep 2147483647 </dev/null >/dev/null 2>&1 &
echo ready >"/.node$dir/ready"
shift
cwd=$1
shift
mkdir -p "$cwd" 2>/dev/null || :
umount -l /.node
unset LIBMOUNT_FORCE_MOUNT2
exec unshare -U --map-user=1000 --map-group=1000 --wd "$cwd" -- "$@"
