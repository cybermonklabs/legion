//! A question about the machine, and how it is answered.
//!
//! The recorder asks while the work runs and the engine asks again later, so the two must give the same text for the same
//! thing. The forms here are the engine's (`tools/incremental/engine/src/world.rs`): the content of a file is the digest of
//! its bytes with ` x` where it may be run, the content of a directory is the digest of a list of its names and kinds, and a
//! path that nobody gets to is `not readable`. What is there and may not be read is that with its stamp ([`unread`]).

use crate::looks::{self, look};
use crate::nobody::stands_after;
use crate::own::split;
use crate::{Ask, Got, mem, opens};
use libc::*;
use sha2::{Digest, Sha256};
use std::borrow::Cow;
use std::ffi::{CStr, CString, OsStr};
use std::fs::File;
use std::io::Read;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::OpenOptionsExt;

/// What a path comes to that nobody gets to, so that no look says what is there. A path that is not there is [`Got::Absent`], and one that
/// cannot be read for any other reason is [`Got::Unknown`], which never equals anything.
pub const REFUSED: &str = "not readable";

/// What a path comes to that leads through something that is no directory, and a directory where something else is. A program
/// gets another error there than for what is missing.
pub const NO_DIRECTORY: &str = "no directory";

/// The names of the facts of the machine that are a question. Each has the same answer while the machine is the same, which
/// is what makes it one; free space and the clock do not and are gaps. [`address`] names one more for each address.
pub const HOST: &[&str] = &[
    "uname",
    "hostname",
    "cpus",
    "processors",
    "memory",
    "identity",
    "limits",
    "nice",
    "interfaces",
    "terminal",
    "tty",
];

/// The name of the fact whether the machine has this address: `address 10.0.0.5`, and `address fe80::1%2` at the second
/// interface.
pub fn address(at: std::net::SocketAddr) -> String {
    match at {
        std::net::SocketAddr::V6(at) if at.scope_id() != 0 => format!("address {}%{}", at.ip(), at.scope_id()),
        at => format!("address {}", at.ip()),
    }
}

/// What [`host`] says of an address that the machine does not have.
pub const NOT_HERE: &str = "not here";

/// What can be asked for with [`Ask::May`]: to read a file or to list a directory, to write to a file or to change the names
/// in a directory, and to run a file or to go through a directory.
pub const RIGHTS: [(&str, c_int); 3] = [("read", R_OK), ("write", W_OK), ("run", X_OK)];

/// The identity of a file's content for as long as nothing writes to it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Stamp {
    /// Its device.
    pub dev: u64,
    /// Its inode.
    pub ino: u64,
    /// Its size.
    pub size: i64,
    /// When its content changed last.
    pub mtime: (i64, i64),
    /// When anything of it changed last.
    pub ctime: (i64, i64),
}

/// The errno of the last call.
pub fn errno() -> i32 {
    std::io::Error::last_os_error().raw_os_error().unwrap_or(0)
}

/// A path as the standard library has it.
pub fn path(path: &[u8]) -> std::path::PathBuf {
    OsStr::from_bytes(path).into()
}

/// A path as a C string, or `None` where it holds a zero byte.
pub fn cstr(path: &[u8]) -> Option<CString> {
    CString::new(path).ok()
}

/// A path as text, with anything that is not UTF-8 written as the replacement character.
pub fn text(path: &[u8]) -> String {
    String::from_utf8_lossy(path).into_owned()
}

/// A file by its device, its number and the time when it was made. The number of one that is gone can be given to a new one.
pub type Born = (u32, u32, u64, i64, u32);

/// Nothing where nothing is there. A file system that keeps no such time gives 0 for it.
pub fn born(path: &[u8]) -> Option<Born> {
    let name = CString::new(path).ok()?;
    let mut of: statx = unsafe { std::mem::zeroed() };
    let done = unsafe { statx(AT_FDCWD, name.as_ptr(), AT_NO_AUTOMOUNT, STATX_INO | STATX_BTIME, &raw mut of) };
    let at = (done == 0).then_some(of.stx_btime)?;
    Some((of.stx_dev_major, of.stx_dev_minor, of.stx_ino, at.tv_sec, at.tv_nsec))
}

/// What is at a path, but for the time of its last use, which is 0.
///
/// Who asks for that time too waits for the host where the disk is one of the host (virtiofs): each read of a file or a link, and each
/// path through a link, makes the time old that this kernel knows, and then it asks for all of it again. That takes 60 us and not 1.
pub fn stat(path: &[u8], follow: bool) -> Result<stat64, i32> {
    let path = cstr(path).ok_or(EINVAL)?;
    let (mut said, mut there): (statx, stat64) = unsafe { std::mem::zeroed() };
    let flags = AT_NO_AUTOMOUNT | if follow { 0 } else { AT_SYMLINK_NOFOLLOW }; // as `stat` and `lstat` do
    let asked = STATX_BASIC_STATS & !STATX_ATIME;
    let ask = || match unsafe { statx(AT_FDCWD, path.as_ptr(), flags, asked, &raw mut said) } {
        0 => Ok(()),
        _ => Err(std::io::Error::last_os_error()),
    };
    look(looks::PLACE, path.as_bytes(), ask)?;
    there.st_dev = makedev(said.stx_dev_major, said.stx_dev_minor);
    there.st_rdev = makedev(said.stx_rdev_major, said.stx_rdev_minor);
    there.st_ino = said.stx_ino;
    there.st_mode = said.stx_mode.into();
    there.st_nlink = said.stx_nlink.into();
    (there.st_uid, there.st_gid) = (said.stx_uid, said.stx_gid);
    there.st_size = said.stx_size.cast_signed();
    (there.st_blksize, there.st_blocks) = (said.stx_blksize.into(), said.stx_blocks.cast_signed());
    (there.st_mtime, there.st_mtime_nsec) = (said.stx_mtime.tv_sec, said.stx_mtime.tv_nsec.into());
    (there.st_ctime, there.st_ctime_nsec) = (said.stx_ctime.tv_sec, said.stx_ctime.tv_nsec.into());
    Ok(there)
}

/// A directory, as it was found at a path.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Directory {
    /// Its device and its inode.
    pub number: (u64, u64),
    /// When it was made, or nothing where the file system does not say it. A new one can get the number of one that is gone.
    pub born: (i64, u32),
    /// When a name last came there or went.
    written: (i64, u32),
    /// When that or anything else about it last changed. `None` where the file system does not say it.
    changed: Option<(i64, u32)>,
}

impl Directory {
    /// Whether somebody moved it since it was found as it `was`, also where it is back by now, or gave it other rights or another time.
    /// A name that comes there or goes gives it both times at once.
    pub fn was_away_since(&self, was: &Self) -> bool {
        (self.number, self.born) == (was.number, was.born)
            && self.changed.is_some()
            && was.changed.is_some()
            && self.changed != was.changed
            && (self.written == was.written || self.changed != Some(self.written))
    }

    /// Whether this look, which began at the `tick` ([`mem::file_tick`]), came between the two times of one change, by one that came later.
    ///
    /// The kernel writes the nanoseconds of the first time before its seconds, so a look in between finds them with the second of the change
    /// before. That counts only where it is the second right before: an older one stays a move, which costs a run that nobody needs.
    ///
    /// A look also gives the time of the last write before that of the change. Where names come and go all the while, it can have the old
    /// time of the write and the time of a change that came during the look, and by the later look more names came. So a time of a change at
    /// or after the tick counts too where the later look has a write at it or after it: a look a little later would have found only that.
    /// One from before the tick stays a move, whatever came after it.
    pub fn is_in_the_middle_of(&self, later: &Self, tick: (i64, i64)) -> bool {
        let is_it = |(seconds, nanos)| [(seconds, nanos), (seconds + 1, nanos)].contains(&later.written);
        let is_during =
            |(seconds, nanos): (i64, u32)| (seconds, i64::from(nanos)) >= tick && later.written >= (seconds, nanos);
        self.number == later.number && self.changed.is_some_and(|changed| is_it(changed) || is_during(changed))
    }

    /// Whether it has the time of the last write that it had as it `was`: no name came there or went since, in another tick.
    pub fn has_the_names_of(&self, was: &Self) -> bool {
        self.written == was.written
    }

    /// Whether anything about it can have changed at or after this tick of the clock of the files ([`mem::file_tick`]). So it is where
    /// the file system does not say when it last changed.
    pub fn can_have_changed_since(&self, tick: (i64, i64)) -> bool {
        self.changed.is_none_or(|(seconds, nanos)| mem::is_since((seconds, nanos.into()), tick))
    }
}

#[cfg(test)]
impl Directory {
    /// The same where the file system says when it last changed, or does not.
    pub fn told(self, is_told: bool) -> Self {
        Self { changed: self.changed.filter(|_| is_told), ..self }
    }

    /// The same as a look finds it that comes between the two times of the change since it `was` so.
    pub fn in_the_middle_since(self, was: &Self) -> Self {
        Self { written: was.written, ..self }
    }

    /// The same with this time of the last change.
    pub fn changed_at(self, changed: (i64, u32)) -> Self {
        Self { changed: Some(changed), ..self }
    }
}

/// The directory at a path.
pub fn directory(path: &[u8]) -> Option<Directory> {
    let name = cstr(path)?;
    let mut there: statx = unsafe { std::mem::zeroed() };
    let asks = STATX_TYPE | STATX_INO | STATX_BTIME | STATX_MTIME | STATX_CTIME;
    look(looks::PLACE, path, || {
        match unsafe { statx(AT_FDCWD, name.as_ptr(), AT_NO_AUTOMOUNT, asks, &raw mut there) } {
            0 => Ok(()),
            _ => Err(std::io::Error::last_os_error()),
        }
    })
    .ok()?;
    if u32::from(there.stx_mode) & S_IFMT != S_IFDIR {
        return None;
    }
    let time = |what: u32, at: statx_timestamp| (there.stx_mask & what != 0).then_some((at.tv_sec, at.tv_nsec));
    Some(Directory {
        number: (makedev(there.stx_dev_major, there.stx_dev_minor), there.stx_ino),
        born: time(STATX_BTIME, there.stx_btime).unwrap_or_default(),
        written: time(STATX_MTIME, there.stx_mtime).unwrap_or_default(),
        changed: time(STATX_CTIME, there.stx_ctime).filter(|_| there.stx_mask & STATX_MTIME != 0),
    })
}

/// Opens a file to read it. Where another process holds it (`F_WRLCK` as a lease) this fails with `EAGAIN` at once: to wait would hold up
/// the recorder, and where the work is that process, the call with which it lets go waits for the recorder.
pub fn open(at: &[u8]) -> Result<Open, i32> {
    let pass = opens::pass(looks::BYTES, at)?;
    let file = look(looks::BYTES, at, || File::options().read(true).custom_flags(O_NONBLOCK).open(path(at)))?;
    Ok(Open { file, _pass: pass })
}

/// A file that the recorder has open.
pub struct Open {
    /// Closed before the pass goes.
    pub file: File,
    _pass: opens::Pass,
}

/// The entries of a directory.
fn entries(at: &[u8]) -> Result<Vec<std::fs::DirEntry>, i32> {
    let _pass = opens::pass(looks::NAMES, at)?;
    look(looks::NAMES, at, || std::fs::read_dir(path(at))?.collect())
}

/// Whether anything is in a directory.
pub fn has_any(at: &[u8]) -> Result<bool, i32> {
    let _pass = opens::pass(looks::NAMES, at)?;
    look(looks::NAMES, at, || std::fs::read_dir(path(at)).map(|mut names| names.next().is_some()))
}

/// The stamp of what a look found.
pub fn stamp(there: &stat64) -> Stamp {
    Stamp {
        dev: there.st_dev,
        ino: there.st_ino,
        size: there.st_size,
        mtime: (there.st_mtime, there.st_mtime_nsec),
        ctime: (there.st_ctime, there.st_ctime_nsec),
    }
}

/// Whether whatever changes from now on at this path gets a later time than this one, which is the last that it had: the seconds and
/// the nanoseconds. All that changes within one tick of the clock of the file system gets the same time.
pub fn tells(path: &[u8], changed: (i64, i64)) -> bool {
    mem::tells(path, changed)
}

/// Reads something of what had this stamp right before, and gives with it the stamp that stands for what was read. None does where a
/// change can keep the stamp: all changes within one tick of the clock have the same time, and one of them can come behind the
/// reader. So the age that counts is the one from before the read, and whatever is kept for a stamp is read by this.
pub fn read_for<T>(path: &[u8], stamp: Stamp, read: impl FnOnce() -> T) -> (T, Option<Stamp>) {
    let tells = mem::tells(path, stamp.ctime);
    (read(), tells.then_some(stamp))
}

/// What a path is, in the one word that the engine uses.
pub fn kind(mode: u32) -> &'static str {
    match mode & S_IFMT {
        S_IFREG => "file",
        S_IFDIR => "directory",
        S_IFLNK => "link",
        S_IFCHR => "character device",
        S_IFBLK => "block device",
        S_IFIFO => "pipe",
        _ => "socket",
    }
}

/// Whether a file is a program: the execute bit of its owner, as the engine and git count it. What this user may run is
/// what [`may`] says.
pub fn runs(mode: u32) -> bool {
    mode & 0o100 != 0
}

/// What an error at a look or a read comes to.
pub fn from(error: i32) -> Got {
    match error {
        ENOENT => Got::Absent,
        ENOTDIR => Got::Found(NO_DIRECTORY.to_owned()),
        EACCES => Got::Found(REFUSED.to_owned()),
        _ => Got::Unknown,
    }
}

/// What a file or a directory comes to that is there, as a look says, and that the kernel does not let this user read.
///
/// It is another answer than that of a path that nobody gets to: a look at it says that it is there, and how large it is. Nobody here can
/// say what it holds, and a program can rest on that all the same: one that may run a file and not read it, or that gives it another name.
/// So its stamp is in the answer, which changes with its content, its size and its rights. Who copies the tree has another one, and runs
/// the unit again. Whether it may be read is what the read came to, and neither its rights nor `access` say that: a rule of the kernel
/// beside them can refuse it too.
fn unread(path: &[u8], there: &stat64) -> Got {
    let what = format!("{REFUSED}: {}", kind(there.st_mode));
    // The kernel makes these up at each look, and gives them a time of then.
    if is_made_up(path) || is_on_made_up(path, there) {
        return Got::Found(what);
    }
    let was = stamp(there);
    // What changes within the same tick of the clock would leave the stamp.
    mem::outlast(was.ctime);
    if !tells(path, was.ctime) || !stat(path, true).is_ok_and(|there| stamp(&there) == was) {
        return Got::Unknown;
    }
    let Stamp { ino, size, ctime: (seconds, parts), .. } = was;
    Got::Found(format!("{what} {ino} of {size} bytes, changed at {seconds}.{parts:09}"))
}

/// What a read comes to that gave this error, of what a look had found right before.
pub fn from_read(path: &[u8], there: &stat64, error: i32) -> Got {
    if matches!(error, EACCES | EPERM) { unread(path, there) } else { from(error) }
}

/// Whether this process may do this with what is at a path: the answer to [`Ask::May`].
///
/// The kernel says it and not the mode, which tells nothing of what root may, of a list of rights beside it (ACL), or of a
/// file system that nobody can write to. It says it in words where a program would get another error each. `open` goes by
/// the effective user with its capabilities, and `access` by the real one, so the answer has both where they can differ.
pub fn may(path: &[u8], what: &str) -> Got {
    let Some(((_, right), path)) = RIGHTS.iter().find(|(name, _)| *name == what).zip(cstr(path)) else {
        return Got::Unknown;
    };
    let ask = |flags: c_int| {
        let mut done = unsafe { syscall(SYS_faccessat2, AT_FDCWD, path.as_ptr(), *right, flags) };
        // Before Linux 5.8 only the real user can be asked for.
        if done != 0 && errno() == ENOSYS {
            done = unsafe { syscall(SYS_faccessat, AT_FDCWD, path.as_ptr(), *right) };
        }
        match if done == 0 { 0 } else { errno() } {
            0 => Got::Found("yes".to_owned()),
            EACCES => Got::Found("no".to_owned()),
            EPERM => Got::Found("nobody may".to_owned()),
            EROFS => Got::Found("nobody may there".to_owned()),
            error => from(error),
        }
    };
    if is_one_user() {
        return ask(AT_EACCESS);
    }
    match (ask(AT_EACCESS), ask(0)) {
        (one, other) if one == other => one,
        (Got::Found(one), Got::Found(other)) => Got::Found(format!("{one}, and for the real user {other}")),
        _ => Got::Unknown,
    }
}

/// Whether the kernel gives the real user of this process what it gives the effective one: they are the same, and it has no
/// capability that `access` leaves out. It leaves out those of each user but root.
fn is_one_user() -> bool {
    static IS_ONE: std::sync::LazyLock<bool> = std::sync::LazyLock::new(|| {
        let (user, group) = unsafe { (getuid(), getgid()) };
        let status = mem::text_of("/proc/self/status").unwrap_or_default();
        let may = status.lines().find_map(|line| line.strip_prefix("CapEff:"));
        let has_none = may.is_some_and(|may| may.trim().bytes().all(|digit| digit == b'0'));
        (user, group) == unsafe { (geteuid(), getegid()) } && (user == 0 || has_none)
    });
    *IS_ONE
}

/// Whether a file has any extended attribute that this process may know of.
pub fn has_attributes(path: &[u8]) -> bool {
    cstr(path).is_some_and(|path| unsafe { listxattr(path.as_ptr(), std::ptr::null_mut(), 0) } != 0)
}

/// Whether the file gives rights to the program that is started from it, beside those of its owner.
pub fn has_capabilities(path: &[u8]) -> bool {
    let name = c"security.capability";
    let Some(path) = cstr(path) else { return false };
    let ask = || match unsafe { getxattr(path.as_ptr(), name.as_ptr(), std::ptr::null_mut(), 0) } {
        size if size >= 0 => Ok(size > 0),
        _ if [ENODATA, EOPNOTSUPP].contains(&errno()) => Ok(false),
        _ => Err(std::io::Error::last_os_error()),
    };
    look("the rights that it gives", path.as_bytes(), ask).unwrap_or(false)
}

/// What the kernel makes up of the machine as it is at this moment, with the fact ([`host`]) that such a file has beside it.
/// Its numbers are others at each read, so no answer about it could ever hold. They are as the time of day: work that rests
/// on them can give another result each time, and nothing says so.
pub fn of_the_moment(path: &[u8]) -> Option<Option<&'static str>> {
    const FILES: [(&[u8], Option<&str>); 13] = [
        (b"meminfo", Some("memory")),
        (b"cpuinfo", Some("processors")),
        (b"stat", Some("processors")),
        (b"uptime", None),
        (b"loadavg", None),
        (b"vmstat", None),
        (b"zoneinfo", None),
        (b"buddyinfo", None),
        (b"diskstats", None),
        (b"interrupts", None),
        (b"softirqs", None),
        (b"schedstat", None),
        (b"pressure", None),
    ];
    // Of a group of processes: what it uses now, beside the limits that it has.
    const OF_A_GROUP: [&[u8]; 8] = [
        b"memory.current",
        b"memory.peak",
        b"memory.stat",
        b"memory.swap.current",
        b"cpu.stat",
        b"io.stat",
        b"pids.current",
        b"cgroup.stat",
    ];
    if let Some(name) = path.strip_prefix(b"/proc/") {
        let name = name.split(|byte| *byte == b'/').next()?;
        return FILES.iter().find(|(one, _)| *one == name).map(|(_, fact)| *fact);
    }
    let name = path.strip_prefix(b"/sys/fs/cgroup/")?.rsplit(|byte| *byte == b'/').next()?;
    (OF_A_GROUP.contains(&name) || name.ends_with(b".pressure")).then_some(None)
}

/// A file whose content the kernel makes at each read, so that its stamp says nothing about it.
pub fn is_made_up(path: &[u8]) -> bool {
    path.starts_with(b"/proc/") || path.starts_with(b"/sys/") || path == b"/proc" || path == b"/sys"
}

/// The same by the file system on which that is which was found at a path, for a path that leads there through a link, such as
/// `/etc/mtab`. Of a link itself, that is the one on which the link is.
pub fn is_on_made_up(path: &[u8], there: &stat64) -> bool {
    use std::collections::HashMap;
    use std::sync::{LazyLock, Mutex};
    static KNOWN: LazyLock<Mutex<HashMap<u64, bool>>> = LazyLock::new(Mutex::default);
    // proc, sysfs, cgroup and cgroup2, debugfs, tracefs, securityfs, bpf
    const KINDS: [u32; 8] =
        [0x9fa0, 0x6265_6572, 0x0027_e0eb, 0x6367_7270, 0x6462_6720, 0x7472_6163, 0x7363_6673, 0xcafe_4a11];
    let mut known = KNOWN.lock().unwrap_or_else(|held| held.into_inner());
    if let Some(is_made_up) = known.get(&there.st_dev) {
        return *is_made_up;
    }
    let mut on: statfs = unsafe { std::mem::zeroed() };
    let flags = if there.st_mode & S_IFMT == S_IFLNK { O_NOFOLLOW } else { 0 };
    let ask = || {
        let held = open_by(path, flags, 0).map_err(std::io::Error::from_raw_os_error)?;
        match unsafe { fstatfs(held.as_raw_fd(), &raw mut on) } {
            0 => Ok(()),
            _ => Err(std::io::Error::last_os_error()),
        }
    };
    if look("the file system that it is on", path, ask).is_err() {
        return false; // another look at a file of this device can say it
    }
    *known.entry(there.st_dev).or_insert(KINDS.contains(&(on.f_type as u32)))
}

/// Whether a path goes through a link of `/proc`, such as `/proc/self/cwd`, which leads another process elsewhere. A link at
/// its end counts where `follows` says so.
///
/// The kernel says of a path that it opens whether there was one. Of any other it can not say it: what a number of the work
/// leads to is not there for the recorder. Then the recorder goes the way itself.
pub fn is_through_proc(path: &[u8], follows: bool) -> bool {
    let said = open_plainly(path, if follows { 0 } else { O_NOFOLLOW }).map(drop);
    leads_through_proc(path, follows, said)
}

/// Opens what a path leads to, without a look into it. It fails with `ELOOP` where a link of `/proc` to what a process has is
/// on the way.
fn open_plainly(path: &[u8], flags: c_int) -> Result<File, i32> {
    const RESOLVE_NO_MAGICLINKS: u64 = 2;
    open_by(path, flags, RESOLVE_NO_MAGICLINKS)
}

/// Opens what a path leads to, without a look into it, on a way that `resolve` allows.
fn open_by(path: &[u8], flags: c_int, resolve: u64) -> Result<File, i32> {
    let name = cstr(path).ok_or(ENOENT)?;
    let how = [(O_PATH | O_CLOEXEC | flags) as u64, 0, resolve];
    let fd = unsafe { syscall(SYS_openat2, AT_FDCWD, name.as_ptr(), how.as_ptr(), size_of_val(&how)) };
    if fd < 0 { Err(errno()) } else { Ok(unsafe { File::from_raw_fd(fd as c_int) }) }
}

/// [`is_through_proc`], where the kernel said this of the whole path.
///
/// Another thread of this program can open a file since then, and the file gets the number in the path. So of the directory
/// too the kernel says in one step whether it is there and no such link leads to it: a second look by itself would find it
/// there, and miss the link.
fn leads_through_proc(path: &[u8], follows: bool, said: Result<(), i32>) -> bool {
    match said {
        Ok(()) => false,
        // No circle of links, since it leads somewhere once such a link counts.
        Err(ELOOP) if stat(path, follows).err() != Some(ELOOP) => true,
        Err(ENOENT) if ends_in_a_plain_directory(path) => false,
        Err(_) => way_into_proc(path, follows).is_some(),
    }
}

/// Whether the way to this path, at which there is nothing, ends in a directory outside of `/proc` to which no such link leads. No link
/// leads on from there.
///
/// Most paths at which there is nothing are in a directory that is there, or in one of a few that are missing too. So this goes up from
/// the path to the first one that is there: the way down from the root asks the kernel about each directory on it.
fn ends_in_a_plain_directory(path: &[u8]) -> bool {
    let is_plain = |dir: File| {
        let mut on: statfs = unsafe { std::mem::zeroed() };
        unsafe { fstatfs(dir.as_raw_fd(), &raw mut on) == 0 && on.f_type as i64 != PROC }
    };
    let mut at = path;
    // A link that is there and leads to nothing can lead into `/proc`.
    while stat(at, false).err() == Some(ENOENT) {
        let up = split(at).0;
        if up.len() >= at.len() {
            return false;
        }
        match open_plainly(up, O_DIRECTORY) {
            Ok(dir) => return is_plain(dir),
            Err(ENOENT) => at = up,
            Err(_) => return false,
        }
    }
    false
}

const PROC: i64 = 0x9fa0;

/// Whether this directory is `/proc`, by whatever name: it can be mounted at more than one place.
pub fn is_proc(dir: &[u8]) -> bool {
    let is_it = |dir: File| {
        let (mut there, mut on): (stat64, statfs) = unsafe { std::mem::zeroed() };
        let is_told = unsafe { fstat64(dir.as_raw_fd(), &raw mut there) | fstatfs(dir.as_raw_fd(), &raw mut on) } == 0;
        is_told && there.st_ino == 1 && on.f_type == PROC
    };
    dir == b"/proc" || open_by(dir, O_NOFOLLOW | O_DIRECTORY, 0).is_ok_and(is_it)
}

/// A path in `/proc` with no `..` before the first link that leads out of there (`cwd`, `root`, `exe`, a descriptor, a mapped file). Up to
/// that all is a directory of the kernel's own, or a link into the directory of the process that asks, so the names alone say the way.
/// Borrowed where the path is straight already.
pub fn straight_in_proc(path: &[u8]) -> Cow<'_, [u8]> {
    let Some(names) = path.strip_prefix(b"/proc/") else { return Cow::Borrowed(path) };
    if !names.split(|byte| *byte == b'/').any(|name| name == b"..") {
        return Cow::Borrowed(path);
    }
    let (mut at, mut names): (Vec<&[u8]>, _) = (Vec::new(), names.split(|byte| *byte == b'/'));
    let leads_out = |at: &[&[u8]]| {
        let of_it = at.get(1..).unwrap_or_default();
        let of_it = if let [b"task", _, of_the_thread @ ..] = of_it { of_the_thread } else { of_it };
        matches!(of_it, [b"cwd" | b"root" | b"exe"] | [b"fd" | b"map_files", _])
    };
    while !leads_out(&at) {
        match names.next() {
            None => break,
            Some(b"" | b".") => {}
            Some(b"..") if at.is_empty() => {
                return Cow::Owned(names.fold(Vec::new(), |way, name| [&way[..], name].join(&b'/')));
            }
            Some(b"..") => _ = at.pop(),
            Some(b"thread-self") if at.is_empty() => at.extend([&b"self"[..], b"task", b"self"]),
            Some(name @ (b"net" | b"mounts")) if at.is_empty() => at.extend([b"self", name]),
            Some(name) => at.push(name),
        }
    }
    let straight = at.into_iter().chain(names).fold(b"/proc".to_vec(), |way, name| [&way[..], name].join(&b'/'));
    if straight == path { Cow::Borrowed(path) } else { Cow::Owned(straight) }
}

/// Where a path comes to `/proc`, by its names and by the links on its way: the rest of it, from `/proc` on, also where that is mounted
/// at another place.
pub fn way_into_proc(path: &[u8], follows: bool) -> Option<Vec<u8>> {
    let names = |path: &[u8]| -> Vec<Vec<u8>> {
        path.split(|byte| *byte == b'/').rev().filter(|name| !name.is_empty()).map(<[u8]>::to_vec).collect()
    };
    let (mut at, mut rest, mut links) = (Vec::new(), names(path), 0);
    while let Some(name) = rest.pop() {
        match &name[..] {
            b"." => continue,
            b".." => {
                at.truncate(at.iter().rposition(|byte| *byte == b'/').unwrap_or(0));
                continue;
            }
            _ => {}
        }
        let dir = at.len();
        at.push(b'/');
        at.extend_from_slice(&name);
        if is_proc(&at) {
            return Some(rest.iter().rev().fold(b"/proc".to_vec(), |way, name| [&way[..], name].join(&b'/')));
        }
        if rest.is_empty() && !follows {
            return None;
        }
        match read_link(&at) {
            Ok(to) => {
                at.truncate(if to.starts_with(b"/") { 0 } else { dir });
                rest.extend(names(&to));
                links += 1;
                if links > 40 {
                    return None; // the kernel follows no more either
                }
            }
            Err(EINVAL) => {} // no link
            Err(_) => return None,
        }
    }
    None
}

/// The digest of these bytes, as the engine writes it.
pub fn digest(bytes: &[u8]) -> String {
    hex(Sha256::new_with_prefix(bytes))
}

fn hex(hash: Sha256) -> String {
    use std::fmt::Write as _;
    hash.finalize().iter().fold(String::with_capacity(64), |mut text, byte| {
        let _ = write!(text, "{byte:02x}");
        text
    })
}

/// Whether somebody has this file open for writing, or mapped so.
///
/// A file gets its time as a `write` begins, and the bytes come after that; through a map they come at any time. So a file
/// that somebody writes to has the same time before and after a read, and other bytes later. Whoever wants to know what a
/// file holds asks this after the first look at its time and before the first byte: a write that begins later moves the time.
///
/// The question is a lease, which the kernel gives for reading only where nobody can write, and which ends here at once. A
/// writer that opens the file in between waits for that, and the signal of the kernel about it is one that does nothing by
/// itself. Fails where nobody can tell: with `EACCES` for a file of somebody else, or as the file system has no leases. Where the
/// kernel lacks the memory to answer, somebody may have it open, so that counts as a yes.
pub fn is_open_for_writing(file: &std::fs::File) -> Result<bool, i32> {
    // Which signal says that somebody waits for the lease (`fcntl(2)`); `libc` has no name for it.
    const F_SETSIG: c_int = 10;
    #[cfg(test)]
    if tests::MISSES_MAPS.get() {
        return Ok(false);
    }
    let ask = |command, value: c_int| {
        #[cfg(test)]
        if let Some(error) = tests::NOBODY_TELLS.get() {
            return Err(error);
        }
        match unsafe { fcntl(file.as_raw_fd(), command, value) } {
            -1 => Err(errno()),
            _ => Ok(()),
        }
    };
    match ask(F_SETSIG, SIGURG).and_then(|()| ask(F_SETLEASE, c_int::from(F_RDLCK))) {
        Ok(()) => ask(F_SETLEASE, c_int::from(F_UNLCK)).map(|()| false),
        Err(EAGAIN | ENOMEM) => Ok(true),
        Err(error) => Err(error),
    }
}

/// Whether what is read of a file from now on stands for its stamp, so that it holds that for as long as the stamp stays.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Stands {
    /// It does.
    Yes,
    /// Somebody can be in the middle of a `write` to it, or write to it through a map: then it holds other bytes later under the same
    /// stamp.
    No,
    /// Nobody can tell. It does once a second read, long enough after the first, gives the same ([`crate::nobody::AGAIN_MS`]).
    Untold,
}

/// Whether what is read of this file from now on stands for its stamp. Whoever opens it after this question moves its time.
///
/// The kernel says who has a file open only to its owner and to who has `CAP_LEASE`. So of a file of somebody else only the write
/// counts that gave it its time ([`mem::can_go_on`]). What the answer "nobody" is worth says [`stands_after`].
pub fn stands(path: &[u8], there: &stat64) -> Stands {
    let me = unsafe { geteuid() };
    let told = if me == 0 || there.st_uid == me {
        match open(path) {
            Err(EAGAIN) => Ok(true),
            open => open.and_then(|open| is_open_for_writing(&open.file)),
        }
    } else {
        Err(EACCES)
    };
    let changed = (there.st_ctime, there.st_ctime_nsec);
    let is = |stands| if stands { Stands::Yes } else { Stands::No };
    match told {
        Ok(true) => Stands::No,
        Err(EACCES) => is(!mem::can_go_on(changed, there.st_size)),
        Err(_) => Stands::Untold,
        Ok(false) => match stands_after(path) {
            // The clock of a file can be ahead of this one by a tick.
            Some(age) => is(age == 0 || mem::age_ms(changed) >= age),
            None => Stands::Untold,
        },
    }
}

/// The digest of a file's bytes as they are, also where somebody has it open for writing.
pub fn digest_at(path: &[u8]) -> Result<String, i32> {
    digest_of(path, open(path)?)
}

/// The digest of a file's bytes, and whether somebody has it open for writing ([`is_open_for_writing`]): then its stamp does
/// not say for how long it holds that.
pub fn hash(path: &[u8]) -> Result<(String, bool), i32> {
    let open = open(path)?;
    let is_held = is_open_for_writing(&open.file) == Ok(true);
    Ok((digest_of(path, open)?, is_held))
}

fn digest_of(path: &[u8], mut open: Open) -> Result<String, i32> {
    let mut hash = Sha256::new();
    let mut part = vec![0u8; 1 << 17];
    loop {
        match look(looks::BYTES, path, || open.file.read(&mut part))? {
            0 => return Ok(hex(hash)),
            size => hash.update(&part[..size]),
        }
    }
}

/// The content of a file, as the answer to [`Ask::File`]: the digest of its bytes with ` x` where it may be run, or the one
/// word that says what it is where it is no file.
pub fn file(path: &[u8], there: &Result<stat64, i32>) -> Got {
    let there = match there {
        Ok(there) => there,
        Err(error) => return from(*error),
    };
    if there.st_mode & S_IFMT != S_IFREG {
        return Got::Found(kind(there.st_mode).to_owned());
    }
    match hash(path) {
        Ok((sum, _)) if runs(there.st_mode) => Got::Found(sum + " x"),
        Ok((sum, _)) => Got::Found(sum),
        Err(error) => from_read(path, there, error),
    }
}

/// The answer to [`Ask::Link`]: where a link points, or the one word that says what is at the path.
pub fn link(path: &[u8], there: &Result<stat64, i32>) -> Got {
    let there = match there {
        Ok(there) => there,
        Err(error) => return from(*error),
    };
    if there.st_mode & S_IFMT != S_IFLNK {
        return Got::Found(kind(there.st_mode).to_owned());
    }
    match target(path, there).map(String::from_utf8) {
        Ok(Ok(to)) => Got::Found(format!("link {to}")),
        Ok(Err(_)) => Got::Unknown,
        // It is there, so this is not what a link comes to that nobody gets to.
        Err(EACCES) => Got::Unknown,
        Err(error) => from(error),
    }
}

/// Where the link at a path leads, or `EINVAL` where no link is there.
pub fn read_link(path: &[u8]) -> Result<Vec<u8>, i32> {
    // What a link of `/proc` says is of who asks and when, so nothing of it is kept and nobody needs its stamp.
    if is_made_up(path) { read_link_now(path) } else { target(path, &stat(path, false)?) }
}

fn read_link_now(path: &[u8]) -> Result<Vec<u8>, i32> {
    let to = look(looks::TARGET, path, || std::fs::read_link(self::path(path)));
    to.map(|to| to.into_os_string().into_encoded_bytes())
}

/// The same, for who has just found this there.
///
/// To read a link waits for the host too where [`stat`] can. What a link says stays the same for as long as it is there, so that is kept
/// for its stamp, by the rule for digests ([`read_for`]), and each unit that asks looks at the stamp. A link that led elsewhere and
/// leads back is a new one, or one that was moved, and that gives it a later time.
///
/// One that is young when it is read is read again the next time: a new link that comes within the same tick of the clock can have the
/// same inode, size and time. How long that is says [`tells`]: one tick of this kernel (1 to 10 ms), where the file system takes its
/// times from there; 50 ms at least where another clock can have given them; and up to two seconds more where it keeps whole seconds.
fn target(path: &[u8], there: &stat64) -> Result<Vec<u8>, i32> {
    use std::collections::HashMap;
    use std::sync::{LazyLock, Mutex};
    /// By path, the stamp of the link that was there and what it said.
    type Known = HashMap<Vec<u8>, (Stamp, Vec<u8>)>;
    static KNOWN: LazyLock<Mutex<Known>> = LazyLock::new(Mutex::default);
    const MOST: usize = 1 << 14;
    let known = || KNOWN.lock().unwrap_or_else(|held| held.into_inner());
    if there.st_mode & S_IFMT != S_IFLNK {
        return Err(EINVAL);
    }
    if !path.starts_with(b"/") || is_made_up(path) || is_on_made_up(path, there) {
        return read_link_now(path);
    }
    if let Some((was, to)) = known().get(path)
        && *was == stamp(there)
    {
        return Ok(to.clone());
    }
    // By the path, a second call can find another link than the first. So the stamp and what it says come from one that is held.
    let mut there: stat64 = unsafe { std::mem::zeroed() };
    let held = look(looks::TARGET, path, || {
        let held = open_by(path, O_NOFOLLOW, 0).map_err(std::io::Error::from_raw_os_error)?;
        match unsafe { fstat64(held.as_raw_fd(), &raw mut there) } {
            0 => Ok(held),
            _ => Err(std::io::Error::last_os_error()),
        }
    })?;
    let (to, stands) = read_for(path, stamp(&there), || {
        let mut to = vec![0u8; PATH_MAX as usize];
        look(looks::TARGET, path, || {
            match unsafe { readlinkat(held.as_raw_fd(), c"".as_ptr(), to.as_mut_ptr().cast(), to.len()) } {
                size @ 0.. => Ok(to[..size.unsigned_abs()].to_vec()),
                _ if there.st_mode & S_IFMT != S_IFLNK => Err(std::io::Error::from_raw_os_error(EINVAL)),
                _ => Err(std::io::Error::last_os_error()),
            }
        })
    });
    let to = to?;
    // gVisor asks another program for its files, and says nothing of when that tells it.
    if let Some(stamp) = stands.filter(|_| crate::notify::works()) {
        let mut known = known();
        if known.len() >= MOST {
            known.clear();
        }
        known.insert(path.to_vec(), (stamp, to.clone()));
    }
    Ok(to)
}

/// The names in a directory with what each is, without `without`: the answer to [`Ask::Dir`].
pub fn dir(path: &[u8], without: &[Vec<u8>]) -> Got {
    let mut names = match names(path) {
        Ok(names) => names,
        Err(error) => {
            return match stat(path, true) {
                Ok(there) if there.st_mode & S_IFMT == S_IFDIR => from_read(path, &there, error),
                _ => from(error),
            };
        }
    };
    names.sort_unstable();
    names.retain(|(name, _)| !without.contains(name));
    Got::Found(list(&names))
}

/// The digest of a sorted list of names with what each one is.
pub fn list(names: &[(Vec<u8>, u32)]) -> String {
    let mut bytes = Vec::new();
    for (name, mode) in names {
        add(&mut bytes, name);
        add(&mut bytes, kind(*mode).as_bytes());
    }
    digest(&bytes)
}

fn add(list: &mut Vec<u8>, part: &[u8]) {
    list.extend_from_slice(&(part.len() as u64).to_le_bytes());
    list.extend_from_slice(part);
}

/// The name of each entry of a directory with what it is. The kind comes from a look at the entry, because a file system
/// may say `unknown` in the listing itself.
pub fn names(path: &[u8]) -> Result<Vec<(Vec<u8>, u32)>, i32> {
    let mut found = Vec::new();
    for entry in entries(path)? {
        let name = entry.file_name().into_encoded_bytes();
        let kind = look(looks::NAMES, path, || entry.file_type())?;
        let mode = if kind.is_dir() {
            S_IFDIR
        } else if kind.is_file() {
            S_IFREG
        } else if kind.is_symlink() {
            S_IFLNK
        } else {
            let whole = [path, b"/", &name].concat();
            stat(&whole, false).map_or(0, |there| there.st_mode & S_IFMT)
        };
        found.push((name, mode));
    }
    Ok(found)
}

/// The value of a variable.
pub fn variable(name: &str) -> Got {
    match std::env::var_os(name) {
        None => Got::Absent,
        Some(value) => value.into_string().map_or(Got::Unknown, Got::Found),
    }
}

/// The network interfaces: the name of each, its kind, whether it is up, and its addresses. And once for each what Go and Node tell of it
/// beside that: its number, its flags, its hardware address, and how large a packet can be.
fn interfaces() -> Option<String> {
    let asks = unsafe { socket(AF_INET, SOCK_DGRAM | SOCK_CLOEXEC, 0) };
    if asks < 0 {
        return None;
    }
    let asks = unsafe { OwnedFd::from_raw_fd(asks) };
    let largest = |name: *const c_char| unsafe {
        let mut of: ifreq = std::mem::zeroed();
        strncpy(of.ifr_name.as_mut_ptr(), name, of.ifr_name.len() - 1);
        match ioctl(asks.as_raw_fd(), SIOCGIFMTU as _, &raw mut of) {
            0 => Some(of.ifr_ifru.ifru_mtu.to_string()),
            _ if errno() == ENODEV => None, // it went this moment
            _ => Some(format!("not told ({})", errno())),
        }
    };
    let mut first: *mut ifaddrs = std::ptr::null_mut();
    if unsafe { getifaddrs(&raw mut first) } != 0 {
        return None;
    }
    let mut found = std::collections::BTreeSet::new();
    let mut at = first;
    while !at.is_null() {
        // SAFETY: the list is whole until it is freed below, and each address is as long as its family says.
        let one = unsafe { &*at };
        let name = text(unsafe { CStr::from_ptr(one.ifa_name) }.to_bytes());
        let flags = one.ifa_flags as c_int;
        let kind = match flags {
            _ if flags & IFF_LOOPBACK != 0 => "loopback",
            _ if flags & IFF_POINTOPOINT != 0 => "point to point",
            _ => "broadcast",
        };
        let is_up = if flags & IFF_UP != 0 { "up" } else { "down" };
        let family = if one.ifa_addr.is_null() { 0 } else { i32::from(unsafe { (*one.ifa_addr).sa_family }) };
        let mask = if family == AF_INET && !one.ifa_netmask.is_null() {
            let mask = unsafe { &*one.ifa_netmask.cast::<sockaddr_in>() };
            format!("/{}", mask.sin_addr.s_addr.count_ones())
        } else if family == AF_INET6 && !one.ifa_netmask.is_null() {
            let mask = unsafe { &*one.ifa_netmask.cast::<sockaddr_in6>() };
            format!("/{}", mask.sin6_addr.s6_addr.iter().map(|byte| byte.count_ones()).sum::<u32>())
        } else {
            String::new()
        };
        let address = match family {
            AF_INET => {
                let address = unsafe { &*one.ifa_addr.cast::<sockaddr_in>() };
                std::net::Ipv4Addr::from(u32::from_be(address.sin_addr.s_addr)).to_string()
            }
            AF_INET6 => {
                let address = unsafe { &*one.ifa_addr.cast::<sockaddr_in6>() };
                std::net::Ipv6Addr::from(address.sin6_addr.s6_addr).to_string()
            }
            AF_PACKET => {
                let link = unsafe { &*one.ifa_addr.cast::<sockaddr_ll>() };
                let bytes = &link.sll_addr[..usize::from(link.sll_halen).min(link.sll_addr.len())];
                let hardware: String = bytes.iter().map(|byte| format!("{byte:02x}")).collect();
                let Some(largest) = largest(one.ifa_name) else {
                    unsafe { freeifaddrs(first) };
                    return None;
                };
                format!("number {} flags {flags:x} hardware {hardware} packets {largest}", link.sll_ifindex)
            }
            _ => String::new(),
        };
        found.insert(format!("{name} {kind} {is_up} {address}{mask}").trim_end().to_owned());
        at = one.ifa_next;
    }
    unsafe { freeifaddrs(first) };
    Some(found.into_iter().collect::<Vec<_>>().join(", "))
}

/// The rows and the columns of the terminal of the session, which a program opens as `/dev/tty`: `Some(None)` where it has none, and
/// nothing where that can not be told now.
pub fn session_terminal() -> Option<Option<(u16, u16)>> {
    let its = unsafe { libc::open(c"/dev/tty".as_ptr(), O_RDWR | O_NOCTTY | O_NONBLOCK | O_CLOEXEC) };
    if its < 0 {
        return if [EMFILE, ENFILE, EINTR].contains(&errno()) { None } else { Some(None) };
    }
    let mut size: winsize = unsafe { std::mem::zeroed() };
    let is_told = unsafe { ioctl(its, TIOCGWINSZ, &raw mut size) } == 0;
    unsafe { close(its) };
    is_told.then_some(Some((size.ws_row, size.ws_col)))
}

/// A fact of the machine. Each name in [`HOST`] has the same answer while the machine and the process are the same.
pub fn host(what: &str) -> Got {
    if let Some(ip) = what.strip_prefix("address ") {
        let at = if ip.contains(':') { format!("[{ip}]:0") } else { format!("{ip}:0") };
        return match at.parse().map(crate::net::has_address) {
            Ok(Ok(is_here)) => Got::Found(if is_here { "here" } else { NOT_HERE }.to_owned()),
            _ => Got::Unknown,
        };
    }
    let found = unsafe {
        match what {
            // The name of the machine is a fact of its own: a client that runs on many machines can accept that one alone.
            "uname" | "hostname" => {
                let mut said: utsname = std::mem::zeroed();
                if uname(&mut said) != 0 {
                    return Got::Unknown;
                }
                let word = |field: &[c_char]| {
                    field.iter().take_while(|byte| **byte != 0).map(|byte| *byte as u8 as char).collect::<String>()
                };
                if what == "hostname" {
                    format!("{} {}", word(&said.nodename), word(&said.domainname))
                } else {
                    let words = [word(&said.sysname), word(&said.release), word(&said.version), word(&said.machine)];
                    words.join(" ")
                }
            }
            // Whether standard error is one, and whether the session has one, which a program opens as `/dev/tty`. The work has
            // both from the client. Mostly both are so or neither is, as at a prompt or in a Job.
            "terminal" => {
                let Some(its) = session_terminal() else { return Got::Unknown };
                let said = match (isatty(2) == 1, its.is_some()) {
                    (true, true) => "yes",
                    (false, false) => "no",
                    (true, false) => "yes, and /dev/tty opens none",
                    (false, true) => "no, and /dev/tty opens one",
                };
                said.to_owned()
            }
            // The second half of that, in the record of a unit that opened it. Who gives each unit a pipe can say that `terminal` does
            // not count, and that says nothing of a unit that goes round the pipe. Whoever has it open can ask for its size.
            "tty" => match session_terminal() {
                Some(Some((rows, columns))) => format!("opens one, {rows} rows of {columns}"),
                Some(None) => "opens none".to_owned(),
                None => return Got::Unknown,
            },
            // How many processors the work may use, not which: the kernel may move it between them at any moment.
            "cpus" => {
                let mut may: cpu_set_t = std::mem::zeroed();
                if sched_getaffinity(0, size_of::<cpu_set_t>(), &mut may) != 0 {
                    return Got::Unknown;
                }
                CPU_COUNT(&may).to_string()
            }
            // Which processors the machine has and what they are, without the speed of each at this moment.
            "processors" => {
                let Ok(all) = mem::text_of("/proc/cpuinfo") else { return Got::Unknown };
                let steady: Vec<&str> = all.lines().filter(|line| !line.starts_with("cpu MHz")).collect();
                digest(steady.join("\n").as_bytes())
            }
            // What the work is given, which in a container is the smaller of the machine's and the group's limit.
            "memory" => {
                let mut all: sysinfo = std::mem::zeroed();
                if libc::sysinfo(&mut all) != 0 {
                    return Got::Unknown;
                }
                let machine = all.totalram * all.mem_unit as u64;
                let group = match mem::text_of("/sys/fs/cgroup/memory.max") {
                    Ok(text) => text.trim().parse::<u64>().ok(),
                    Err(error) if from(error) != Got::Unknown => None,
                    Err(_) => return Got::Unknown,
                };
                machine.min(group.unwrap_or(u64::MAX)).to_string()
            }
            // Who the work runs as and what it makes files as. Its groups are here too: a call asks for them, and they are
            // the same while the work runs.
            "identity" => {
                let mut groups = vec![0 as gid_t; getgroups(0, std::ptr::null_mut()).max(0) as usize];
                let count = getgroups(groups.len() as c_int, groups.as_mut_ptr());
                if count != groups.len() as c_int {
                    return Got::Unknown;
                }
                // From the kernel's own text: `umask` would set it for a moment, and for every thread of the client.
                let Ok(status) = mem::text_of("/proc/self/status") else { return Got::Unknown };
                let field = |name: &str| {
                    let value = status.lines().find_map(|line| line.strip_prefix(name)?.strip_prefix(':'));
                    value.map_or_else(|| "not told".to_owned(), |value| value.trim().to_owned())
                };
                groups.sort_unstable();
                let (mask, may) = (field("Umask"), field("CapEff"));
                format!("uid {} gid {} groups {groups:?} umask {mask} capabilities {may}", getuid(), getgid())
            }
            "limits" => (0..16)
                .map(|which| {
                    let mut limit: rlimit = std::mem::zeroed();
                    getrlimit(which, &mut limit);
                    format!("{} {}", limit.rlim_cur as i64, limit.rlim_max as i64)
                })
                .collect::<Vec<String>>()
                .join(", "),
            // Its priority: its niceness, its way of being scheduled with the priority in it, and its priority for the disk. A
            // process starts with the client's, and the work can ask for its own, by `getpriority`, `nice`, `sched_getattr`
            // or `/proc/self/stat`. Somebody can change it between two runs, as `renice` does.
            "nice" => {
                let mut param: sched_param = std::mem::zeroed();
                sched_getparam(0, &mut param);
                let (nice, way, disk) =
                    (getpriority(PRIO_PROCESS, 0), sched_getscheduler(0), syscall(SYS_ioprio_get, 1, 0));
                format!("nice {nice} policy {way} priority {} disk {disk}", param.sched_priority)
            }
            "interfaces" => return interfaces().map_or(Got::Unknown, Got::Found),
            _ => return Got::Unknown,
        }
    };
    Got::Found(found)
}

/// Today's answer to a question that the engine owns. The engine answers the same questions in the same way; the tests of
/// the engine hold the two against each other.
pub fn now(ask: &Ask) -> Got {
    match ask {
        Ask::File(path) => file(path.as_bytes(), &stat(path.as_bytes(), true)),
        Ask::Link(path) => link(path.as_bytes(), &stat(path.as_bytes(), false)),
        Ask::Dir(path, without) => {
            dir(path.as_bytes(), &without.iter().map(|name| name.as_bytes().to_vec()).collect::<Vec<_>>())
        }
        Ask::Others(path, own) => {
            let own: Vec<Vec<u8>> = own.iter().map(|name| name.as_bytes().to_vec()).collect();
            // Where something on the way is no directory, that is no empty list.
            match stat(path.as_bytes(), true) {
                Err(ENOENT) => Got::Found(list(&[])),
                Err(error) => from(error),
                Ok(there) if there.st_mode & S_IFMT != S_IFDIR => from(ENOTDIR),
                Ok(_) => dir(path.as_bytes(), &own),
            }
        }
        Ask::May(path, what) => may(path.as_bytes(), what),
        Ask::Variable(name) => variable(name),
        Ask::Host(what) => host(what),
        // Only the client knows where a place is.
        Ask::Place(_) | Ask::Told(..) => Got::Unknown,
    }
}

/// The path of a C string.
pub fn bytes(path: &CStr) -> &[u8] {
    path.to_bytes()
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use std::path::PathBuf;

    /// The times are those that a look found at the turn of a second while names came and went, and the look after it.
    #[test]
    fn a_look_in_the_middle_of_a_change_can_find_the_second_before() {
        let found =
            |written, changed| Directory { number: (2304, 31_935_189), born: (0, 0), written, changed: Some(changed) };
        let was = found((1_798_797_750, 995_893_157), (1_798_797_750, 995_893_157));
        let middle = |changed| found(was.written, changed);
        let both = |time| found(time, time);
        // The later look has the write of that change, or of one that came after it.
        let (next, more) = (both((1_798_797_751, 11_050_647)), both((1_798_797_751, 512_000_000)));
        // The look began at the turn of the second, or two seconds before.
        let (turn, before) = ((1_798_797_751, 0), (1_798_797_749, 0));
        let table = [
            ("the whole time", (1_798_797_751, 11_050_647), turn, next, true),
            ("the second before", (1_798_797_750, 11_050_647), turn, next, true),
            ("two seconds before", (1_798_797_749, 11_050_647), turn, next, false),
            ("the second after", (1_798_797_752, 11_050_647), turn, next, false),
            ("the second before, other nanoseconds", (1_798_797_750, 11_050_646), turn, next, false),
            // Where names came on, a change that the look found counts only where it came after the look began.
            ("the whole time, names came on", (1_798_797_751, 11_050_647), turn, more, true),
            (
                "two seconds before, names came on, the look began before it",
                (1_798_797_749, 11_050_647),
                before,
                more,
                true,
            ),
            ("two seconds before, names came on", (1_798_797_749, 11_050_647), turn, more, false),
            ("the second before, names came on", (1_798_797_750, 11_050_647), turn, more, false),
            ("after the write of the later look", (1_798_797_752, 11_050_647), before, more, false),
        ];
        for (what, changed, tick, later, is) in table {
            assert!(middle(changed).was_away_since(&was), "{what}: alone it looks like a move");
            assert_eq!(middle(changed).is_in_the_middle_of(&later, tick), is, "{what}");
        }
    }

    /// Nobody can say what it holds, so whatever can change that has to be another answer, and so has a way there that is shut.
    #[test]
    fn what_may_not_be_read_is_another_answer_once_it_or_the_way_to_it_changes() {
        use std::fs::{Permissions, create_dir, rename, set_permissions, write};
        use std::os::unix::fs::PermissionsExt;
        if unsafe { geteuid() } == 0 {
            return println!("NOT CHECKED: root may read everything");
        }
        // Each look has to give an answer, and the other tests here can have all the files open that one process may have.
        if !mem::tests::is_alone_in("answer", "what_may_not_be_read_is_another_answer_once_it_or_the_way_to_it_changes")
        {
            return;
        }
        let d = std::env::temp_dir().canonicalize().unwrap().join(format!("observer-unread-{}", std::process::id()));
        let (way, other) = (d.join("way"), d.join("other"));
        [&d, &way].into_iter().for_each(|dir| create_dir(dir).unwrap());
        let may = |at: &PathBuf, mode: u32| set_permissions(at, Permissions::from_mode(mode)).unwrap();
        let (is_file, is_dir) = (way.join("f"), way.join("d"));
        write(&is_file, "a").unwrap();
        create_dir(&is_dir).unwrap();
        let changes = |at: &PathBuf, does: &dyn Fn()| {
            may(at, 0o755);
            does();
            may(at, 0);
        };
        let file = || now(&Ask::File(is_file.display().to_string()));
        let dir = || now(&Ask::Dir(is_dir.display().to_string(), Vec::new()));
        let mut said = Vec::new();
        let mut says = |what: &str, got: &dyn Fn() -> Got| {
            let (one, again) = (got(), got());
            assert!(matches!(&one, Got::Found(text) if text.starts_with(REFUSED)), "{what}: {one:?}");
            assert_eq!(one, again, "{what}: nothing changed");
            assert!(!said.contains(&one), "{what}: {one:?} was there before: {said:?}");
            said.push(one);
        };
        changes(&is_file, &|| {});
        says("the file", &file);
        changes(&is_file, &|| write(&is_file, "b").unwrap());
        says("other bytes", &file);
        changes(&is_file, &|| write(&is_file, "bb").unwrap());
        says("more bytes", &file);
        let looks = || stat(is_file.as_os_str().as_bytes(), true).unwrap();
        let had = looks();
        may(&is_file, 0o200);
        let has = looks();
        assert_eq!((had.st_size, had.st_mtime, had.st_mtime_nsec), (has.st_size, has.st_mtime, has.st_mtime_nsec));
        says("other rights, and nobody may read it all the same", &file);
        write(&other, "bb").unwrap();
        may(&other, 0);
        rename(&other, &is_file).unwrap();
        says("another file in its place", &file);
        changes(&is_dir, &|| {});
        says("the directory", &dir);
        changes(&is_dir, &|| write(is_dir.join("x"), "").unwrap());
        says("one more name", &dir);
        may(&way, 0);
        says("the way is shut", &file);
        assert_eq!((file(), dir()), (Got::Found(REFUSED.to_owned()), Got::Found(REFUSED.to_owned())));
        may(&way, 0o755);
        may(&is_dir, 0o755);
        std::fs::remove_dir_all(&d).unwrap();
    }

    thread_local! {
        /// The error with which the kernel tells this thread nothing about who writes to a file, as of a file of another user.
        pub static NOBODY_TELLS: std::cell::Cell<Option<i32>> = const { std::cell::Cell::new(None) };
        /// Whether the kernel tells this thread that nobody writes to a file that somebody has mapped, as a layered file system does.
        pub static MISSES_MAPS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    }

    #[test]
    fn a_way_in_proc_is_straight_up_to_what_leads_out_of_it() {
        for (path, way) in [
            ("/proc/self/cwd/../a", "/proc/self/cwd/../a"),
            ("/proc/sys/../self/cwd/a", "/proc/self/cwd/a"),
            ("/proc/sys/../self/cwd/../a", "/proc/self/cwd/../a"),
            ("/proc/self/fd/../cwd/a", "/proc/self/cwd/a"),
            ("/proc/self/fd/7/../a", "/proc/self/fd/7/../a"),
            ("/proc/self/task/../cwd/..", "/proc/self/cwd/.."),
            ("/proc/self/task/7/fd/../cwd/a", "/proc/self/task/7/cwd/a"),
            ("/proc/thread-self/../../cwd/a", "/proc/self/cwd/a"),
            ("/proc/net/../cwd/a", "/proc/self/cwd/a"),
            ("/proc/self/../7/root/../a", "/proc/7/root/../a"),
            ("/proc/self/../../a/../b", "/a/../b"),
            ("/proc/../../a", "/../a"),
            ("/proc/self/..", "/proc"),
            ("/a/../proc/self/cwd/a", "/a/../proc/self/cwd/a"),
        ] {
            assert_eq!(OsStr::from_bytes(&straight_in_proc(path.as_bytes())), way, "{path}");
            assert!(matches!(straight_in_proc(way.as_bytes()), Cow::Borrowed(_)), "{way}: this one is straight");
        }
    }

    #[test]
    fn who_writes_to_a_file_is_nobody_only_where_the_kernel_could_answer() {
        // A process that another test makes has the file open for writing too until its program starts. One that
        // starts no program has the lock, and each of the others is over in a moment.
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let at = std::env::temp_dir().join(format!("observer-lease-{}", std::process::id()));
        std::fs::write(&at, "a").unwrap();
        for (error, is_held) in [(None, false), (Some(EACCES), false), (Some(EINVAL), false), (Some(ENOMEM), true)] {
            NOBODY_TELLS.set(error);
            let says = || hash(at.as_os_str().as_bytes()).unwrap().1;
            let is_so = (0..500).any(|_| {
                says() == is_held || {
                    std::thread::sleep(std::time::Duration::from_millis(2));
                    false
                }
            });
            assert!(is_so, "{error:?}: it never says {is_held}");
        }
        NOBODY_TELLS.set(None);
        std::fs::remove_file(&at).unwrap();
    }

    /// The answer is kept for the whole disk, and no other test is on this one.
    #[test]
    fn a_link_that_leads_into_proc_is_not_made_up_by_the_kernel_and_what_it_leads_to_is() {
        let link = PathBuf::from(format!("/dev/shm/observer-into-proc-{}", std::process::id()));
        std::os::unix::fs::symlink("/proc/self/mounts", &link).unwrap();
        let path = link.as_os_str().as_encoded_bytes();
        let is_one = [false, true].map(|follow| is_on_made_up(path, &stat(path, follow).unwrap()));
        std::fs::remove_file(&link).unwrap();
        assert_eq!(is_one, [false, true]);
    }

    /// Two new links after each other can have one inode, one size and one time. Where the first one was read by then, nothing of it
    /// stands for the second one.
    #[test]
    fn what_a_link_says_is_not_kept_while_a_new_one_can_have_its_stamp() {
        let at = std::env::temp_dir().join(format!("observer-young-link-{}", std::process::id()));
        std::fs::create_dir(&at).unwrap();
        let link = at.join("l");
        let path = link.as_os_str().as_encoded_bytes();
        let (mut alike, mut wrong) = (0, 0);
        for _ in 0..2000 {
            std::os::unix::fs::symlink("one", &link).unwrap();
            let was = stamp(&stat(path, false).unwrap());
            assert_eq!(read_link(path), Ok(b"one".to_vec()));
            std::fs::remove_file(&link).unwrap();
            std::os::unix::fs::symlink("two", &link).unwrap();
            alike += usize::from(stamp(&stat(path, false).unwrap()) == was);
            wrong += usize::from(read_link(path) != Ok(b"two".to_vec()));
            std::fs::remove_file(&link).unwrap();
        }
        // An old one is kept: with this stamp nobody reads it again.
        std::os::unix::fs::symlink("old", &link).unwrap();
        std::thread::sleep(std::time::Duration::from_millis(100));
        let there = stat(path, false).unwrap();
        assert_eq!((read_link(path), target(path, &there)), (Ok(b"old".to_vec()), Ok(b"old".to_vec())));
        std::fs::remove_file(&link).unwrap();
        assert_eq!((target(path, &there), read_link(path)), (Ok(b"old".to_vec()), Err(ENOENT)));
        std::fs::remove_dir(&at).unwrap();
        println!("a new link had the stamp of the one before {alike} times of 2000");
        assert_eq!(wrong, 0, "of {alike} with the same stamp");
    }

    /// As the kernel cuts the name `abcdefghijklmn\u{e9}`, where the program that uses the recorder has it.
    #[test]
    fn a_name_that_is_no_text_hides_nothing_of_who_the_work_runs_as() {
        let own = std::fs::read("/proc/self/comm").unwrap();
        let before = host("identity");
        let half = b"abcdefghijklmn\xc3";
        std::fs::write("/proc/self/comm", half).unwrap();
        let (named, now) = (std::fs::read("/proc/self/comm").unwrap(), host("identity"));
        std::fs::write("/proc/self/comm", own.trim_ascii_end()).unwrap();
        assert_eq!(named.trim_ascii_end(), half);
        assert_eq!(now, before);
    }

    #[test]
    fn a_number_that_a_file_gets_between_two_looks_is_a_link_of_proc_all_the_same() {
        // The kernel gives out the lowest number that is free, so no other test gets this one.
        const NUMBER: c_int = 900;
        let at = std::env::temp_dir().join(format!("observer-number-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&at);
        std::fs::create_dir_all(&at).unwrap();
        std::os::unix::fs::symlink("/proc/self/fd", at.join("fd")).unwrap();
        let path = |name: &str| at.join(name).into_os_string().into_encoded_bytes();
        let plain = path("none");
        let look = |path: &[u8]| open_plainly(path, 0).map(drop);

        for below in ["none", "none/deep", "none/deep/er"].map(|name| path(&format!("fd/{NUMBER}/{name}"))) {
            let before = look(&below);
            assert_eq!(before, Err(ENOENT), "no file has the number");
            assert!(leads_through_proc(&below, true, before));
            let dir = File::open(&at).unwrap();
            assert_eq!(unsafe { dup3(dir.as_raw_fd(), NUMBER, O_CLOEXEC) }, NUMBER);
            assert!(leads_through_proc(&below, true, before), "a directory got it after the first look");
            let while_open = look(&below);
            assert_eq!(while_open, Err(ELOOP));
            unsafe { close(NUMBER) };
            assert!(leads_through_proc(&below, true, while_open), "it went after the first look");
        }

        assert_eq!(look(&plain), Err(ENOENT));
        assert!(!is_through_proc(&plain, true), "nothing on this way leads to /proc");
        std::fs::remove_dir_all(&at).unwrap();
    }

    /// Where nothing is at a path, the closest directory that is there says where its way ends. A link that leads to nothing is there
    /// itself, and where it leads says more.
    #[test]
    fn a_path_in_directories_that_are_missing_leads_into_proc_only_by_a_link_that_does() {
        let at = std::env::temp_dir().join(format!("observer-missing-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&at);
        std::fs::create_dir_all(at.join("dir")).unwrap();
        let link = |to: &str, name: &str| std::os::unix::fs::symlink(to, at.join(name)).unwrap();
        link("/proc/self/fd/901/x", "into");
        link("/proc/self", "self");
        link("nowhere", "gone");
        link("dir", "to-dir");
        let leads = |name: &str| {
            let path = at.join(name).into_os_string().into_encoded_bytes();
            assert_eq!(stat(&path, true).err(), Some(ENOENT), "{name}");
            let is_plain = ends_in_a_plain_directory(&path);
            (is_through_proc(&path, true), is_plain)
        };
        for name in ["a", "a/b", "a/b/c/d", "dir/a/b", "to-dir/a/b", "dir/a/../b", "dir/a/b/", "a//b/./c"] {
            assert_eq!(leads(name), (false, true), "{name}");
        }
        for name in ["into", "into/a", "into/a/b/c", "into/../a", "self/fd/901/a/b", "self/none/a"] {
            assert_eq!(leads(name), (true, false), "{name}");
        }
        // It leads to nothing outside of `/proc`: the whole way says so.
        for name in ["gone", "gone/a", "gone/a/b"] {
            assert_eq!(leads(name), (false, false), "{name}");
        }
        std::fs::remove_dir_all(&at).unwrap();
    }
}
