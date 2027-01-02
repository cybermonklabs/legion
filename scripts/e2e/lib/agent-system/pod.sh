#!/bin/sh
# usage: pod.sh CONTAINER_DIR WORKING_DIR COMMAND...
#   The first process of a container. It runs as root of a user namespace of its own, with mount and
#   process namespaces, and becomes the container's command as user 1000.
#   CONTAINER_DIR/mounts has one line for each mount: source, path, ro or rw, with tabs between.
#   A line with "gone" in the place of ro or rw hides the path of the image: the upper directory
#   of its overlay gets a whiteout, since the container may not delete files of the image.
#   Each directory of the image is an overlay of its own, since no overlay may stand on a directory
#   with mounts below it, such as /. What the container writes outside its volumes is in memory.
set -eu
export LIBMOUNT_FORCE_MOUNT2=always
dir=$1
root=$dir/root
tab=$(printf '\t')
mkdir -p "$root"
mount -t tmpfs root "$root"
mkdir "$root/.layers" "$root/.node" "$root/dev" "$root/proc" "$root/sys" "$root/tmp" "$root/root"
chmod 0755 "$root"
chmod 1777 "$root/tmp"
cp -rP --preserve=mode,timestamps /etc "$root/etc" 2>/dev/null || [ -e "$root/etc/passwd" ]
for one in /*; do
  name=${one#/}
  if [ -L "$one" ]; then
    cp -P "$one" "$root/$name"
  elif [ -d "$one" ] && [ ! -d "$root/$name" ]; then
    mkdir "$root/$name"
    mountpoint -q "$one" || mkdir -p "$root/.layers/$name/upper" "$root/.layers/$name/work"
  fi
done
while IFS=$tab read -r source path how; do
  path=$(realpath -m "$path")
  rest=${path#/}
  name=${rest%%/*}
  if [ -d "$root/.layers/$name" ]; then path=$root/.layers/$name/upper${path#"/$name"}; else path=$root$path; fi
  if [ "$how" = gone ]; then
    mkdir -p "${path%/*}" && mknod "$path" c 0 0
    continue
  fi
  if [ -d "$source" ]; then mkdir -p "$path"; else mkdir -p "${path%/*}" && : >"$path"; fi
done <"$dir/mounts"
for one in "$root"/.layers/*; do
  name=${one##*/}
  mount -t overlay overlay -o "lowerdir=/$name,upperdir=$one/upper,workdir=$one/work" "$root/$name"
done
cd "$root"
/usr/sbin/pivot_root . .node
cd /
mount --rbind /.node/dev /dev
mount --rbind /.node/sys /sys
mount -t proc proc /proc
while IFS=$tab read -r source path how; do
  [ "$how" != gone ] || continue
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
