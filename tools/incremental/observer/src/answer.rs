//! A question about the machine, and how it is answered.
//!
//! The recorder asks while the work runs and the engine asks again later, so the two must give the same text for the same
//! thing. The forms here are the engine's (`tools/incremental/engine/src/world.rs`): the content of a file is the digest of
//! its bytes with ` x` where it may be run, the content of a directory is the digest of a list of its names and kinds, and a
//! path that cannot be read is `not readable`.

use crate::nobody::stands_after;
use crate::own::split;
use crate::{Ask, Got, mem};
use libc::*;
use sha2::{Digest, Sha256};
use std::ffi::{CStr, CString, OsStr};
use std::fs::File;
use std::io::Read;
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::ffi::OsStrExt;
use std::path::Path;

/// What a path that exists and cannot be read comes to. A path that is not there is [`Got::Absent`], and one that cannot be
/// read for any other reason is [`Got::Unknown`], which never equals anything.
pub const REFUSED: &str = "not readable";

/// What a path comes to that leads through something that is no directory, and a directory where something else is. A program
/// gets another error there than for what is missing.
pub const NO_DIRECTORY: &str = "no directory";

/// The names of the facts of the machine that are a question. Each has the same answer while the machine is the same, which
/// is what makes it one; free space and the clock do not and are gaps. [`address`] names one more for each address.
pub const HOST: &[&str] =
    &["uname", "hostname", "cpus", "processors", "memory", "identity", "limits", "nice", "interfaces", "terminal"];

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

/// What is at a path, but for the time of its last use, which is 0.
///
/// Who asks for that time too waits for the host where the disk is one of the host (virtiofs): each read of a file or a link, and each
/// path through a link, makes the time old that this kernel knows, and then it asks for all of it again. That takes 60 us and not 1.
pub fn stat(path: &[u8], follow: bool) -> Result<stat64, i32> {
    let path = cstr(path).ok_or(EINVAL)?;
    let (mut said, mut there): (statx, stat64) = unsafe { std::mem::zeroed() };
    let flags = AT_NO_AUTOMOUNT | if follow { 0 } else { AT_SYMLINK_NOFOLLOW }; // as `stat` and `lstat` do
    if unsafe { statx(AT_FDCWD, path.as_ptr(), flags, STATX_BASIC_STATS & !STATX_ATIME, &raw mut said) } != 0 {
        return Err(errno());
    }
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
        EACCES | EPERM => Got::Found(REFUSED.to_owned()),
        _ => Got::Unknown,
    }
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
        let status = crate::mem::text_of("/proc/self/status").unwrap_or_default();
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
    cstr(path).is_some_and(|path| unsafe { getxattr(path.as_ptr(), name.as_ptr(), std::ptr::null_mut(), 0) } > 0)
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
    let mut known = KNOWN.lock().unwrap_or_else(|held| held.into_inner());
    *known.entry(there.st_dev).or_insert_with(|| {
        // proc, sysfs, cgroup and cgroup2, debugfs, tracefs, securityfs, bpf
        const KINDS: [u32; 8] =
            [0x9fa0, 0x6265_6572, 0x0027_e0eb, 0x6367_7270, 0x6462_6720, 0x7472_6163, 0x7363_6673, 0xcafe_4a11];
        let mut on: statfs = unsafe { std::mem::zeroed() };
        let flags = if there.st_mode & S_IFMT == S_IFLNK { O_NOFOLLOW } else { 0 };
        let asked = open_by(path, flags, 0).is_ok_and(|held| unsafe { fstatfs(held.as_raw_fd(), &raw mut on) } == 0);
        asked && KINDS.contains(&(on.f_type as u32))
    })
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
    let is_plain = |dir: File| {
        let mut there: stat64 = unsafe { std::mem::zeroed() };
        unsafe { fstat64(dir.as_raw_fd(), &raw mut there) == 0 && !is_in_proc(&there) }
    };
    match said {
        Ok(()) => false,
        // Most looks that fail do so in a directory that is there. No link leads on from there.
        Err(ENOENT) if stat(path, false).is_err() && open_plainly(split(path).0, O_DIRECTORY).is_ok_and(is_plain) => {
            false
        }
        Err(_) => enters_proc(path, follows),
    }
}

fn is_in_proc(there: &stat64) -> bool {
    static PROC: std::sync::LazyLock<Option<u64>> =
        std::sync::LazyLock::new(|| stat(b"/proc", true).ok().map(|there| there.st_dev));
    *PROC == Some(there.st_dev)
}

/// Whether a path comes to `/proc`, by its names and by the links on its way.
fn enters_proc(path: &[u8], follows: bool) -> bool {
    use std::os::unix::ffi::OsStrExt;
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
        if at == b"/proc" {
            return true;
        }
        if rest.is_empty() && !follows {
            return false;
        }
        match std::fs::read_link(std::ffi::OsStr::from_bytes(&at)).map_err(|error| error.raw_os_error()) {
            Ok(to) => {
                let to = to.as_os_str().as_bytes();
                at.truncate(if to.starts_with(b"/") { 0 } else { dir });
                rest.extend(names(to));
                links += 1;
                if links > 40 {
                    return false; // the kernel follows no more either
                }
            }
            Err(Some(EINVAL)) => {} // no link
            Err(_) => return false,
        }
    }
    false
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
/// itself. Fails where nobody can tell: with `EACCES` for a file of somebody else, or as the file system has no leases.
pub fn is_open_for_writing(file: &std::fs::File) -> Result<bool, i32> {
    // Which signal says that somebody waits for the lease (`fcntl(2)`); `libc` has no name for it.
    const F_SETSIG: c_int = 10;
    #[cfg(test)]
    if tests::NOBODY_TELLS.get() {
        return Err(EACCES);
    }
    #[cfg(test)]
    if tests::MISSES_MAPS.get() {
        return Ok(false);
    }
    let ask = |command, value: c_int| match unsafe { fcntl(file.as_raw_fd(), command, value) } {
        -1 => Err(errno()),
        _ => Ok(()),
    };
    ask(F_SETSIG, SIGURG)?;
    match ask(F_SETLEASE, c_int::from(F_RDLCK)) {
        Ok(()) => ask(F_SETLEASE, c_int::from(F_UNLCK)).map(|()| false),
        Err(EAGAIN) => Ok(true),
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
        let file = File::open(Path::new(OsStr::from_bytes(path))).map_err(|error| error.raw_os_error().unwrap_or(EIO));
        file.and_then(|file| is_open_for_writing(&file))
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
    digest_of(File::open(Path::new(OsStr::from_bytes(path))).map_err(|error| error.raw_os_error().unwrap_or(EIO))?)
}

/// The digest of a file's bytes. Fails with `EBUSY` where somebody has it open for writing ([`is_open_for_writing`]).
pub fn hash(path: &[u8]) -> Result<String, i32> {
    let file = File::open(Path::new(OsStr::from_bytes(path))).map_err(|e| e.raw_os_error().unwrap_or(EIO))?;
    if is_open_for_writing(&file) == Ok(true) {
        return Err(EBUSY);
    }
    digest_of(file)
}

fn digest_of(mut file: std::fs::File) -> Result<String, i32> {
    let mut hash = Sha256::new();
    let mut part = vec![0u8; 1 << 17];
    loop {
        match file.read(&mut part) {
            Ok(0) => return Ok(hex(hash)),
            Ok(size) => hash.update(&part[..size]),
            Err(error) => return Err(error.raw_os_error().unwrap_or(EIO)),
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
        Ok(sum) if runs(there.st_mode) => Got::Found(sum + " x"),
        Ok(sum) => Got::Found(sum),
        Err(error) => from(error),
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
        Err(error) => from(error),
    }
}

/// Where the link at a path leads, or `EINVAL` where no link is there.
pub fn read_link(path: &[u8]) -> Result<Vec<u8>, i32> {
    target(path, &stat(path, false)?)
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
    // What a link of `/proc` says is of who asks and when.
    if !path.starts_with(b"/") || is_made_up(path) || is_on_made_up(path, there) {
        let to = std::fs::read_link(Path::new(OsStr::from_bytes(path)));
        return to
            .map(|to| to.into_os_string().into_encoded_bytes())
            .map_err(|error| error.raw_os_error().unwrap_or(EIO));
    }
    if let Some((was, to)) = known().get(path)
        && *was == stamp(there)
    {
        return Ok(to.clone());
    }
    // By the path, a second call can find another link than the first. So the stamp and what it says come from one that is held.
    let held = open_by(path, O_NOFOLLOW, 0)?;
    let mut there: stat64 = unsafe { std::mem::zeroed() };
    if unsafe { fstat64(held.as_raw_fd(), &raw mut there) } != 0 {
        return Err(errno());
    }
    let (to, stands) = read_for(path, stamp(&there), || {
        let mut to = vec![0u8; PATH_MAX as usize];
        match unsafe { readlinkat(held.as_raw_fd(), c"".as_ptr(), to.as_mut_ptr().cast(), to.len()) } {
            size @ 0.. => Ok(to[..size.unsigned_abs()].to_vec()),
            _ if there.st_mode & S_IFMT != S_IFLNK => Err(EINVAL),
            _ => Err(errno()),
        }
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

/// The links that the kernel goes through on its way to this path, each by a name without another link in it.
pub fn links(path: &[u8], follow: bool) -> Vec<Vec<u8>> {
    const RESOLVE_NO_SYMLINKS: u64 = 4;
    // Most paths have none, and that is one call. It fails for the first thing in the way: with one of these, that is no link.
    if let Ok(_) | Err(ENOENT | ENOTDIR | EACCES) =
        open_by(path, if follow { 0 } else { O_NOFOLLOW }, RESOLVE_NO_SYMLINKS)
    {
        return Vec::new();
    }
    let parts = |path: &[u8]| -> Vec<Vec<u8>> {
        path.split(|byte| *byte == b'/').filter(|part| !matches!(*part, b"" | b".")).rev().map(<[u8]>::to_vec).collect()
    };
    let (mut at, mut todo, mut found) = (Vec::new(), parts(path), Vec::new());
    while let Some(part) = todo.pop() {
        if part == b".." {
            at.truncate(at.iter().rposition(|byte| *byte == b'/').unwrap_or(0));
            continue;
        }
        let next = [&at[..], b"/", &part].concat();
        let to = if follow || !todo.is_empty() { read_link(&next).ok() } else { None };
        let Some(to) = to else {
            at = next;
            continue;
        };
        if found.len() == 40 {
            break; // the kernel gives up there too
        }
        found.push(next);
        if to.starts_with(b"/") {
            at.clear();
        }
        todo.extend(parts(&to));
    }
    found
}

/// The names in a directory with what each is, without `without`: the answer to [`Ask::Dir`].
pub fn dir(path: &[u8], without: &[Vec<u8>]) -> Got {
    let mut names = match names(path) {
        Ok(names) => names,
        Err(error) => return from(error),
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
    let read = std::fs::read_dir(Path::new(OsStr::from_bytes(path))).map_err(|e| e.raw_os_error().unwrap_or(EIO))?;
    for entry in read {
        let entry = entry.map_err(|e| e.raw_os_error().unwrap_or(EIO))?;
        let name = entry.file_name().into_encoded_bytes();
        let kind = entry.file_type().map_err(|e| e.raw_os_error().unwrap_or(EIO))?;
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

/// The network interfaces: the name of each, its kind, whether it is up, and its addresses.
fn interfaces() -> Option<String> {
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
            _ => String::new(),
        };
        found.insert(format!("{name} {kind} {is_up} {address}{mask}").trim_end().to_owned());
        at = one.ifa_next;
    }
    unsafe { freeifaddrs(first) };
    Some(found.into_iter().collect::<Vec<_>>().join(", "))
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
            // Whether standard error is one, which the work has from the client.
            "terminal" => if isatty(2) == 1 { "yes" } else { "no" }.to_owned(),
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
                let Ok(all) = std::fs::read_to_string("/proc/cpuinfo") else { return Got::Unknown };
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
                let group = std::fs::read_to_string("/sys/fs/cgroup/memory.max").ok();
                let group = group.and_then(|text| text.trim().parse::<u64>().ok());
                machine.min(group.unwrap_or(u64::MAX)).to_string()
            }
            // Who the work runs as and what it makes files as. Its groups are here too: a call asks for them, and they are
            // the same while the work runs.
            "identity" => {
                let mut groups = [0 as gid_t; 256];
                let count = getgroups(groups.len() as c_int, groups.as_mut_ptr()).max(0) as usize;
                // From the kernel's own text: `umask` would set it for a moment, and for every thread of the client.
                let Ok(status) = crate::mem::text_of("/proc/self/status") else { return Got::Unknown };
                let field = |name: &str| {
                    let value = status.lines().find_map(|line| line.strip_prefix(name)?.strip_prefix(':'));
                    value.map_or_else(|| "not told".to_owned(), |value| value.trim().to_owned())
                };
                let mut groups = groups[..count].to_vec();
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

    thread_local! {
        /// Whether the kernel tells this thread nothing about who writes to a file, as of a file of another user.
        pub static NOBODY_TELLS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
        /// Whether the kernel tells this thread that nobody writes to a file that somebody has mapped, as a layered file system does.
        pub static MISSES_MAPS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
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
        let (below, plain) = (path(&format!("fd/{NUMBER}/none")), path("none"));
        let look = |path: &[u8]| open_plainly(path, 0).map(drop);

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

        assert_eq!(look(&plain), Err(ENOENT));
        assert!(!is_through_proc(&plain, true), "nothing on this way leads to /proc");
        std::fs::remove_dir_all(&at).unwrap();
    }
}
