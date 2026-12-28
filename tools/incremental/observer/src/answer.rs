//! A question about the machine, and how it is answered.
//!
//! The recorder asks while the work runs and the engine asks again later, so the two must give the same text for the same
//! thing. The forms here are the engine's (`tools/incremental/engine/src/world.rs`): the content of a file is the digest of
//! its bytes with ` x` where it may be run, the content of a directory is the digest of a list of its names and kinds, and a
//! path that cannot be read is `not readable`.

use crate::{Ask, Got};
use libc::*;
use sha2::{Digest, Sha256};
use std::ffi::{CStr, CString, OsStr};
use std::io::Read;
use std::os::unix::ffi::OsStrExt;
use std::path::Path;

/// What a path that exists and cannot be read comes to. A path that is not there is [`Got::Absent`], and one that cannot be
/// read for any other reason is [`Got::Unknown`], which never equals anything.
pub const REFUSED: &str = "not readable";

/// The names of the facts of the machine that are a question. Each has the same answer while the machine is the same, which
/// is what makes it one; free space and the clock do not and are gaps.
pub const HOST: &[&str] = &[
    "uname",
    "hostname",
    "cpus",
    "memory",
    "identity",
    "interfaces",
    "terminal",
    "filesystems",
    "priority",
    "limit cpu",
    "limit fsize",
    "limit data",
    "limit stack",
    "limit core",
    "limit rss",
    "limit nproc",
    "limit nofile",
    "limit memlock",
    "limit as",
    "limit locks",
    "limit sigpending",
    "limit msgqueue",
    "limit nice",
    "limit rtprio",
    "limit rttime",
];

/// The limits of a process in the order of the kernel's numbers for them: the name of each question, and whether the kernel
/// holds a process to it that never asks. A question about such a one is in every record.
///
/// The others count only for work that asked for them. Two of them do nothing (`rss`, `locks`). Two say what a process may do
/// to a priority (`nice`, `rtprio`), so they count for work that changes one, too. Three hold for all processes of a user
/// together, so what else runs there decides about them, and the kernel makes some of them from the size of the machine: a
/// record that always held them would never fit on another one. Where one of these three refuses a call, such as a fork,
/// the record does not say so, and [`crate::NEVER_SEEN`] names that.
pub const LIMITS: [(&str, bool); 16] = [
    ("limit cpu", true),
    ("limit fsize", true),
    ("limit data", true),
    ("limit stack", true),
    ("limit core", true),
    ("limit rss", false),
    ("limit nproc", false),
    ("limit nofile", true),
    ("limit memlock", true),
    ("limit as", true),
    ("limit locks", false),
    ("limit sigpending", false),
    ("limit msgqueue", false),
    ("limit nice", false),
    ("limit rtprio", false),
    ("limit rttime", true),
];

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

/// What is at a path.
pub fn stat(path: &[u8], follow: bool) -> Result<stat64, i32> {
    let Some(path) = cstr(path) else {
        return Err(EINVAL);
    };
    let mut there: stat64 = unsafe { std::mem::zeroed() };
    let flags = if follow { 0 } else { AT_SYMLINK_NOFOLLOW };
    match unsafe { fstatat64(AT_FDCWD, path.as_ptr(), &mut there, flags) } {
        0 => Ok(there),
        _ => Err(errno()),
    }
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

/// Whether a file may be run.
pub fn runs(mode: u32) -> bool {
    mode & 0o111 != 0
}

/// What an error at a look or a read comes to.
pub fn from(error: i32) -> Got {
    match error {
        ENOENT | ENOTDIR => Got::Absent,
        EACCES | EPERM => Got::Found(REFUSED.to_owned()),
        _ => Got::Unknown,
    }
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

/// A file whose content the kernel makes at each read, so that its stamp says nothing about it.
pub fn is_made_up(path: &[u8]) -> bool {
    path.starts_with(b"/proc/") || path.starts_with(b"/sys/") || path == b"/proc" || path == b"/sys"
}

/// The same by the file system that the file is on, for a path that leads there through a link, such as `/etc/mtab`.
pub fn is_on_made_up(path: &[u8], there: &stat64) -> bool {
    // proc, sysfs, cgroup and cgroup2, debugfs, tracefs, securityfs, bpf
    const KINDS: [u32; 8] =
        [PROC, 0x6265_6572, 0x0027_e0eb, 0x6367_7270, 0x6462_6720, 0x7472_6163, 0x7363_6673, 0xcafe_4a11];
    KINDS.contains(&kind_of(path, there))
}

/// Whether a file is in some `/proc`, wherever that is mounted.
pub fn is_on_proc(path: &[u8], there: &stat64) -> bool {
    kind_of(path, there) == PROC
}

const PROC: u32 = 0x9fa0;

/// The kind of the file system that a file is on, or 0.
fn kind_of(path: &[u8], there: &stat64) -> u32 {
    use std::collections::HashMap;
    use std::sync::{LazyLock, Mutex};
    static KNOWN: LazyLock<Mutex<HashMap<u64, u32>>> = LazyLock::new(Mutex::default);
    let mut known = KNOWN.lock().unwrap_or_else(|held| held.into_inner());
    *known.entry(there.st_dev).or_insert_with(|| {
        let mut on: statfs = unsafe { std::mem::zeroed() };
        let asked = cstr(path).is_some_and(|path| unsafe { statfs(path.as_ptr(), &raw mut on) } == 0);
        if asked { on.f_type as u32 } else { 0 }
    })
}

/// Whether a path goes through a link of `/proc`, such as `/proc/self/cwd`, which leads another process elsewhere.
pub fn is_through_proc(path: &[u8]) -> bool {
    const RESOLVE_NO_MAGICLINKS: u64 = 2;
    let Some(path) = cstr(path) else { return false };
    let how = [(O_PATH | O_CLOEXEC) as u64, 0, RESOLVE_NO_MAGICLINKS];
    let fd = unsafe { syscall(SYS_openat2, AT_FDCWD, path.as_ptr(), how.as_ptr(), size_of_val(&how)) };
    if fd >= 0 {
        unsafe { close(fd as c_int) };
        return false;
    }
    match errno() {
        ELOOP => true,
        // Linux before 5.6, and gVisor in its release of 2026-07-21.
        ENOSYS => leads_through_proc(path.to_bytes()),
        _ => false,
    }
}

/// Whether a link in this directory is one of those by which `/proc`, wherever it is mounted, leads to what a process has open.
fn is_at_a_process(dir: &[u8]) -> bool {
    let name = dir.rsplit(|byte| *byte == b'/').next().unwrap_or(dir);
    let is_one =
        !name.is_empty() && name.iter().all(u8::is_ascii_digit) || [&b"fd"[..], b"map_files", b"ns"].contains(&name);
    is_one && stat(dir, true).is_ok_and(|there| is_on_proc(dir, &there))
}

/// The same with one look at each name on the way. Every link below the directory of a process in `/proc` leads by what that
/// process has.
fn leads_through_proc(path: &[u8]) -> bool {
    let names = |path: &[u8]| -> Vec<Vec<u8>> {
        let names = path.split(|byte| *byte == b'/').filter(|name| !name.is_empty() && *name != b".");
        names.rev().map(<[u8]>::to_vec).collect()
    };
    let (mut at, mut left, mut links) = (Vec::new(), names(path), 0);
    while let Some(name) = left.pop() {
        if name == b".." {
            at.truncate(at.iter().rposition(|byte| *byte == b'/').unwrap_or(0));
            continue;
        }
        let next = [&at[..], b"/", &name].concat();
        let Ok(to) = std::fs::read_link(Path::new(OsStr::from_bytes(&next))) else {
            at = next;
            continue;
        };
        links += 1;
        if links > 40 || is_at_a_process(&at) {
            return true;
        }
        let to = to.into_os_string().into_encoded_bytes();
        if to.starts_with(b"/") {
            at.clear();
        }
        left.extend(names(&to));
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

/// The digest of a file's bytes.
pub fn hash(path: &[u8]) -> Result<String, i32> {
    let mut file =
        std::fs::File::open(Path::new(OsStr::from_bytes(path))).map_err(|e| e.raw_os_error().unwrap_or(EIO))?;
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
    match std::fs::read_link(Path::new(OsStr::from_bytes(path))) {
        Ok(to) => match to.into_os_string().into_string() {
            Ok(to) => Got::Found(format!("link {to}")),
            Err(_) => Got::Unknown,
        },
        Err(error) => from(error.raw_os_error().unwrap_or(EIO)),
    }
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
                let status = std::fs::read_to_string("/proc/self/status").unwrap_or_default();
                let field = |name: &str| {
                    let value = status.lines().find_map(|line| line.strip_prefix(name)?.strip_prefix(':'));
                    value.map_or_else(|| "not told".to_owned(), |value| value.trim().to_owned())
                };
                let mut groups = groups[..count].to_vec();
                groups.sort_unstable();
                let (mask, may) = (field("Umask"), field("CapEff"));
                format!("uid {} gid {} groups {groups:?} umask {mask} capabilities {may}", getuid(), getgid())
            }
            // How the kernel ranks the process among others, for the processor and for the disk. The calls themselves, since
            // musl refuses some of them.
            "priority" => {
                let mut real_time: c_int = 0;
                let policy = syscall(SYS_sched_getscheduler, 0);
                syscall(SYS_sched_getparam, 0, &raw mut real_time);
                let disk = syscall(SYS_ioprio_get, 1, 0);
                format!("nice {} policy {policy} {real_time} disk {disk}", getpriority(PRIO_PROCESS, 0))
            }
            // What the process may use now, and up to where it may raise that itself.
            _ if what.starts_with("limit ") => {
                let Some(which) = LIMITS.iter().position(|(name, _)| *name == what) else { return Got::Unknown };
                let mut limit: rlimit = std::mem::zeroed();
                if getrlimit(which as _, &mut limit) != 0 {
                    return Got::Unknown;
                }
                let word = |much: rlim_t| if much == RLIM_INFINITY { "unlimited".to_owned() } else { much.to_string() };
                format!("{} of {}", word(limit.rlim_cur), word(limit.rlim_max))
            }
            "interfaces" => return interfaces().map_or(Got::Unknown, Got::Found),
            // What the kernel can mount. Each program with libselinux reads that, such as `ls`, and gVisor gives the lines in
            // another order at each read.
            "filesystems" => {
                let Ok(text) = std::fs::read_to_string("/proc/filesystems") else { return Got::Unknown };
                let mut lines: Vec<String> =
                    text.lines().map(|line| line.split_whitespace().collect::<Vec<_>>().join(" ")).collect();
                lines.sort_unstable();
                lines.join(", ")
            }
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
                Ok(there) if there.st_mode & S_IFMT != S_IFDIR => Got::Absent,
                Ok(_) => dir(path.as_bytes(), &own),
            }
        }
        Ask::Variable(name) => variable(name),
        Ask::Host(what) => host(what),
    }
}

/// The path of a C string.
pub fn bytes(path: &CStr) -> &[u8] {
    path.to_bytes()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_path_through_a_link_of_a_process_is_found_with_and_without_the_call() {
        let d = std::env::temp_dir().canonicalize().unwrap().join(format!("observer-links-{}", std::process::id()));
        std::fs::create_dir_all(d.join("s")).unwrap();
        for (name, to) in
            [("own", "/proc/self/cwd"), ("up", "s/../own/x"), ("plain", "s"), ("loop", "loop"), ("gone", "no")]
        {
            std::os::unix::fs::symlink(to, d.join(name)).unwrap();
        }
        let below = |name: &str| d.join(name).into_os_string().into_encoded_bytes();
        let paths = [
            (below("own"), true),
            (below("own/a/b"), true),
            (below("up"), true),
            (below("loop"), true),
            (below("plain/../s"), false),
            (below("plain/no/one"), false),
            (below("gone"), false),
            (b"/proc/self/cwd".to_vec(), true),
            (b"/proc/thread-self/root/tmp".to_vec(), true),
            (b"/proc/self/status".to_vec(), false),
            (b"/proc/mounts".to_vec(), false),
            (b"/proc/self/../uptime".to_vec(), false),
        ];
        for (path, wants) in paths {
            assert_eq!(leads_through_proc(&path), wants, "{}", text(&path));
            assert_eq!(is_through_proc(&path), wants, "by the call: {}", text(&path));
        }
        std::fs::remove_dir_all(d).unwrap();
    }

    /// `/proc` can be mounted once more, under any name. This program runs itself again where it may do that.
    #[test]
    fn a_link_of_a_process_below_a_second_proc_is_found_with_and_without_the_call() {
        if let Some(second) = std::env::var_os("SECOND_PROC") {
            for (name, wants) in
                [("self/cwd", true), ("self/root/tmp", true), ("self/status", false), ("uptime", false)]
            {
                let path = Path::new(&second).join(name).into_os_string().into_encoded_bytes();
                assert_eq!(leads_through_proc(&path), wants, "{}", text(&path));
                assert_eq!(is_through_proc(&path), wants, "by the call: {}", text(&path));
            }
            return;
        }
        let second = std::env::temp_dir().canonicalize().unwrap().join(format!("observer-proc-{}", std::process::id()));
        std::fs::create_dir_all(&second).unwrap();
        let line = r#"mount --rbind /proc "$SECOND_PROC" && exec "$0" a_link_of_a_process_below --nocapture"#;
        let mut again = std::process::Command::new("unshare");
        again.args(["-rm", "/bin/sh", "-c", line]).arg(std::env::current_exe().unwrap()).env("SECOND_PROC", &second);
        let ran = again.output().unwrap();
        let said = String::from_utf8_lossy(&ran.stdout);
        if said.contains("running 1 test") {
            assert!(ran.status.success(), "{said}{}", String::from_utf8_lossy(&ran.stderr));
        } else {
            eprintln!("NOT TRIED, this machine refuses the mount: {}", String::from_utf8_lossy(&ran.stderr));
        }
        std::fs::remove_dir(second).unwrap();
    }
}
