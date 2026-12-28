//! Reads of a process that waits in a call: its memory, its working directory, its descriptors.

use crate::answer::errno;
use libc::*;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::ffi::OsStringExt;
use std::path::Path;

const PAGE: usize = 4096;

/// Reads up to `buf.len()` bytes at `at`; fewer where the memory ends at a page boundary.
fn read(tid: i32, at: u64, buf: &mut [u8]) -> Result<usize, i32> {
    // The kernel does not split one remote piece, so each page is a piece of its own.
    let mut parts = [iovec { iov_base: std::ptr::null_mut(), iov_len: 0 }; 3];
    let (mut n, mut done) = (0, 0);
    while done < buf.len() && n < parts.len() {
        let from = at as usize + done;
        let len = (PAGE - from % PAGE).min(buf.len() - done);
        parts[n] = iovec { iov_base: from as *mut c_void, iov_len: len };
        n += 1;
        done += len;
    }
    let to = iovec { iov_base: buf.as_mut_ptr().cast(), iov_len: done };
    match unsafe { process_vm_readv(tid, &to, 1, parts.as_ptr(), n as c_ulong, 0) } {
        r if r < 0 => Err(errno()),
        r => Ok(r as usize),
    }
}

pub fn words<const N: usize>(tid: i32, at: u64) -> Result<[u64; N], i32> {
    let mut b = [0u8; 64];
    let len = N * 8;
    if read(tid, at, &mut b[..len])? < len {
        return Err(EFAULT);
    }
    Ok(std::array::from_fn(|i| u64::from_ne_bytes(b[i * 8..i * 8 + 8].try_into().unwrap())))
}

pub fn is_empty(tid: i32, at: u64) -> bool {
    let mut b = [1u8];
    at == 0 || (read(tid, at, &mut b) == Ok(1) && b[0] == 0)
}

/// A path argument, made absolute. Empty where the call gave an empty path.
/// With that, whether it ends in a slash or in `/.`, so that the kernel follows a link there.
pub fn path(tid: i32, dir: i32, at: u64) -> Result<(Vec<u8>, bool), i32> {
    let mut b = [0u8; PATH_MAX as usize];
    // Most paths are short: read one small piece first.
    let mut got = read(tid, at, &mut b[..256])?;
    let end = loop {
        match b[..got].iter().position(|c| *c == 0) {
            Some(i) => break i,
            None if got >= b.len() => return Err(EFAULT), // the kernel refuses it too: too long
            None => match read(tid, at + got as u64, &mut b[got..])? {
                0 => return Err(EFAULT),
                n => got += n,
            },
        }
    };
    if end == 0 {
        return Ok((Vec::new(), false));
    }
    let follows = b[..end].ends_with(b"/") || b[..end].ends_with(b"/.");
    if b[0] == b'/' {
        return Ok((clean(&b[..end]), follows));
    }
    let mut base = if dir == AT_FDCWD { link(&format!("/proc/{tid}/cwd"))? } else { fd_path(tid, dir)? };
    base.push(b'/');
    base.extend_from_slice(&b[..end]);
    Ok((clean(&base), follows))
}

pub fn absolute(tid: i32, dir: i32, path: &[u8]) -> Vec<u8> {
    if path.starts_with(b"/") {
        return clean(path);
    }
    let base = if dir == AT_FDCWD { link(&format!("/proc/{tid}/cwd")) } else { fd_path(tid, dir) };
    let mut base = base.unwrap_or_default();
    base.push(b'/');
    base.extend_from_slice(path);
    clean(&base)
}

/// Drops empty and `.` names. A `..` stays: over a link it is not the name before it.
fn clean(p: &[u8]) -> Vec<u8> {
    // Nearly every path is clean already.
    let is_odd = |pair: &[u8]| pair[0] == b'/' && (pair[1] == b'/' || pair[1] == b'.');
    if p.len() > 1 && !p.ends_with(b"/") && !p.windows(2).any(is_odd) {
        return p.to_vec();
    }
    let mut out = Vec::with_capacity(p.len());
    for name in p.split(|b| *b == b'/') {
        if !name.is_empty() && name != b"." {
            out.push(b'/');
            out.extend_from_slice(name);
        }
    }
    if out.is_empty() {
        out.push(b'/');
    }
    out
}

fn link(p: &str) -> Result<Vec<u8>, i32> {
    std::fs::read_link(p).map(|p| p.into_os_string().into_vec()).map_err(|e| e.raw_os_error().unwrap_or(EIO))
}

pub fn fd_path(tid: i32, fd: i32) -> Result<Vec<u8>, i32> {
    link(&format!("/proc/{tid}/fd/{fd}"))
}

/// The regular files that a process has open, by device and inode. `None` where that can not be read.
pub fn open_files(pid: i32) -> Option<Vec<(u64, u64)>> {
    use std::os::unix::fs::MetadataExt;
    let mut found = Vec::new();
    for entry in std::fs::read_dir(format!("/proc/{pid}/fd")).ok()? {
        // The process goes on while this reads, so one can be closed by now.
        match std::fs::metadata(entry.ok()?.path()) {
            Ok(there) if there.is_file() => found.push((there.dev(), there.ino())),
            Ok(_) => {}
            Err(error) if error.raw_os_error() == Some(ENOENT) => {}
            Err(_) => return None,
        }
    }
    Some(found)
}

/// A link of a process in /proc: `cwd`, `root`, `exe`, `fd/N`.
pub fn proc_link(pid: i32, what: &[u8]) -> Result<Vec<u8>, i32> {
    link(&format!("/proc/{pid}/{}", String::from_utf8_lossy(what)))
}

pub fn cwd(tid: i32) -> Result<Vec<u8>, i32> {
    proc_link(tid, b"cwd")
}

pub fn realpath(p: &[u8]) -> Option<Vec<u8>> {
    std::fs::canonicalize(Path::new(std::ffi::OsStr::from_bytes(p))).ok().map(|p| p.into_os_string().into_vec())
}

/// Where a chain of links that ends at nothing ends.
pub fn link_end(p: &[u8]) -> Vec<u8> {
    let mut at = p.to_vec();
    for _ in 0..40 {
        let Ok(to) = std::fs::read_link(Path::new(std::ffi::OsStr::from_bytes(&at))) else {
            break;
        };
        let to = to.into_os_string().into_vec();
        at = if to.starts_with(b"/") {
            to
        } else {
            let dir = at.iter().rposition(|b| *b == b'/').unwrap_or(0);
            clean(&[&at[..dir], b"/", &to].concat())
        };
    }
    at
}

/// The start of a program's file.
pub fn head(p: &[u8]) -> Option<Vec<u8>> {
    use std::io::Read;
    use std::os::unix::fs::OpenOptionsExt;
    // Only a file can be a program. A FIFO would keep the recorder waiting for somebody who writes to it.
    let f = std::fs::File::options()
        .read(true)
        .custom_flags(O_NONBLOCK)
        .open(Path::new(std::ffi::OsStr::from_bytes(p)))
        .ok()?;
    if !f.metadata().ok()?.is_file() {
        return None;
    }
    let mut b = Vec::with_capacity(PAGE);
    f.take(PAGE as u64).read_to_end(&mut b).ok()?;
    Some(b)
}

/// The loader that a dynamic program names (PT_INTERP), which the kernel opens itself.
pub fn elf_loader(p: &[u8], head: &[u8]) -> Result<Option<Vec<u8>>, ()> {
    use std::os::unix::fs::FileExt;
    let num = |at: usize, n: usize| -> Result<u64, ()> {
        let mut v = [0u8; 8];
        v[..n].copy_from_slice(head.get(at..at + n).ok_or(())?);
        Ok(u64::from_le_bytes(v))
    };
    if head.get(4) != Some(&2) {
        return Err(()); // a 32-bit program
    }
    let (off, size, count) = (num(32, 8)? as usize, num(54, 2)? as usize, num(56, 2)? as usize);
    for i in 0..count {
        let ph = off + i * size;
        if num(ph, 4)? == 3 {
            let (at, len) = (num(ph + 8, 8)?, num(ph + 32, 8)? as usize);
            let mut b = vec![0u8; len.min(PAGE)];
            let f = std::fs::File::open(Path::new(std::ffi::OsStr::from_bytes(p))).map_err(|_| ())?;
            f.read_exact_at(&mut b, at).map_err(|_| ())?;
            return Ok(Some(b.split(|c| *c == 0).next().unwrap_or(b"").to_vec()));
        }
    }
    Ok(None)
}

pub fn sockaddr(tid: i32, at: u64, len: usize) -> Result<Vec<u8>, i32> {
    let mut b = vec![0u8; len.min(128)];
    if at == 0 || b.is_empty() {
        return Ok(b);
    }
    let n = read(tid, at, &mut b)?;
    b.truncate(n);
    Ok(b)
}

/// Whether a process has the network that the recorder has.
pub fn has_our_network(tid: i32) -> bool {
    let ours = link("/proc/self/ns/net");
    ours.is_ok() && ours == link(&format!("/proc/{tid}/ns/net"))
}

/// The kernel's number for a socket, the same for every process that holds it.
pub fn socket_inode(tid: i32, fd: i32) -> Option<u64> {
    let l = fd_path(tid, fd).ok()?;
    std::str::from_utf8(&l).ok()?.strip_prefix("socket:[")?.strip_suffix(']')?.parse().ok()
}

/// The name that the kernel gives the protocol of a socket (lsof asks the same way).
pub fn socket_name(tid: i32, fd: i32) -> Result<Vec<u8>, i32> {
    let path = std::ffi::CString::new(format!("/proc/{tid}/fd/{fd}")).map_err(|_| EINVAL)?;
    let mut name = [0u8; 32];
    let size =
        unsafe { getxattr(path.as_ptr(), c"system.sockprotoname".as_ptr(), name.as_mut_ptr().cast(), name.len()) };
    if size < 0 {
        return Err(errno());
    }
    Ok(name[..size as usize].split(|byte| *byte == 0).next().unwrap_or(b"").to_vec())
}

/// TCP or UDP.
pub fn socket_protocol(tid: i32, fd: i32) -> Result<i32, i32> {
    match &socket_name(tid, fd)?[..] {
        b"TCP" | b"TCPv6" => Ok(IPPROTO_TCP),
        b"UDP" | b"UDPv6" => Ok(IPPROTO_UDP),
        _ => Err(EPROTONOSUPPORT),
    }
}

/// The parent of a process and when it began, in ticks since the machine started.
pub fn process(pid: i32) -> Option<(i32, u64)> {
    let text = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    // The name of its program comes second, and can hold anything.
    let mut words = text[text.rfind(')')? + 1..].split_ascii_whitespace().skip(1);
    let parent = words.next()?.parse().ok()?;
    Some((parent, words.nth(17)?.parse().ok()?))
}

/// When a process began, and a number that is another one after each start of a program in it: where its stack begins. gVisor
/// says 0 for that, and there it is where the kernel put the random bytes that each program gets.
pub fn program(pid: i32) -> Option<(u64, u64)> {
    let text = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let mut words = text[text.rfind(')')? + 1..].split_ascii_whitespace().skip(19);
    let (began, stack) = (words.next()?.parse().ok()?, words.nth(5)?.parse().ok()?);
    Some((began, if stack == 0 { random_bytes(pid).unwrap_or(0) } else { stack }))
}

/// Where the random bytes are that the kernel gave a program at its start.
fn random_bytes(pid: i32) -> Option<u64> {
    let words = std::fs::read(format!("/proc/{pid}/auxv")).ok()?;
    let mut words = words.as_chunks().0.iter().map(|word| u64::from_ne_bytes(*word));
    std::iter::from_fn(|| Some((words.next()?, words.next()?))).find(|(key, _)| *key == AT_RANDOM).map(|(_, at)| at)
}

/// The time now, as [`process`] gives it.
pub fn now() -> u64 {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_BOOTTIME, &raw mut now) };
    let ticks = unsafe { sysconf(_SC_CLK_TCK) }.max(1).unsigned_abs();
    now.tv_sec.unsigned_abs() * ticks + now.tv_nsec.unsigned_abs() * ticks / 1_000_000_000
}

/// A process that began at this time or later and still runs, below `by`, or as an orphan of the work. `first` is the first
/// process of the work. `is_adopted` says of a parent and of the time at which its child began, whether it only took it in.
pub fn started_below(by: i32, first: i32, at: u64, is_adopted: &dyn Fn(i32, u64) -> bool) -> Option<i32> {
    let me = std::process::id().cast_signed();
    let names = std::fs::read_dir("/proc").ok()?.filter_map(|entry| entry.ok()?.file_name().to_str()?.parse().ok());
    let all: std::collections::HashMap<i32, (i32, u64)> = names.filter_map(|pid| Some((pid, process(pid)?))).collect();
    let is_below = |pid: i32| {
        let mut at = pid;
        for _ in 0..64 {
            match all.get(&at) {
                Some((parent, _)) if *parent == by => return true,
                // Another recorder in this program has a first process of its own.
                Some((parent, _)) if *parent == me => return at != first && !is_owned(at),
                Some((parent, began)) if is_adopted(*parent, *began) => return true,
                Some((parent, _)) => at = *parent,
                None => return false,
            }
        }
        false
    };
    // A process that has ended and that its parent did not bury yet can answer nobody.
    let runs = |pid: i32| std::fs::read_to_string(format!("/proc/{pid}/stat")).is_ok_and(|text| !text.contains(") Z "));
    all.iter().find(|(pid, (_, began))| began + 1 >= at && is_below(**pid) && runs(**pid)).map(|(pid, _)| *pid)
}

fn status(pid: i32, key: &str) -> Option<i32> {
    let s = std::fs::read_to_string(format!("/proc/{pid}/status")).ok()?;
    s.lines().find_map(|l| l.strip_prefix(key)?.strip_prefix(':')?.trim().parse().ok())
}

/// The process that a thread belongs to.
pub fn group(tid: i32) -> i32 {
    status(tid, "Tgid").unwrap_or(tid)
}

/// The thread's process and every process above it, up to and without the recorder. The kernel uses its numbers again, so
/// a caller forgets these at each mark.
pub fn parents(tid: i32) -> Vec<i32> {
    let me = std::process::id() as i32;
    let mut chain = Vec::new();
    let mut at = group(tid);
    while at > 1 && at != me && chain.len() < 64 {
        chain.push(at);
        match status(at, "PPid") {
            Some(up) => at = up,
            None => break,
        }
    }
    chain
}

/// Whether a thread has ended, also where nobody has buried it yet.
pub fn is_dead(tid: i32) -> bool {
    let state = |text: String| text[text.rfind(')')? + 1..].split_ascii_whitespace().next().map(str::to_owned);
    match std::fs::read_to_string(format!("/proc/{tid}/stat")) {
        Ok(text) => matches!(state(text).as_deref(), Some("Z" | "X")),
        Err(_) => true,
    }
}

/// Whether a thread of this very process sleeps, in a call that a signal could end.
pub fn sleeps(tid: i32) -> bool {
    let text = std::fs::read_to_string(format!("/proc/self/task/{tid}/stat")).unwrap_or_default();
    text.rfind(')').is_some_and(|end| text[end..].starts_with(") S "))
}

/// The processes that a [`crate::Watched`] waits for itself. Nothing else may bury one of them: two recorders can run in
/// one process, and each has to hear how its own work ended.
static OWNED: std::sync::Mutex<Vec<i32>> = std::sync::Mutex::new(Vec::new());

/// Says that this process is waited for by its own recorder.
pub fn own(pid: i32) {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).push(pid);
}

/// Says that nobody waits for it any more.
pub fn disown(pid: i32) {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).retain(|other| *other != pid);
}

fn is_owned(pid: i32) -> bool {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).contains(&pid)
}

/// Buries the orphans of the work, which this process is given (`PR_SET_CHILD_SUBREAPER`). Without this the chain of
/// parents breaks, and a process that nobody buried still holds the filter.
pub fn bury() {
    loop {
        // Looks at the next one that ended without taking it, so that another recorder's own process stays.
        let mut about: siginfo_t = unsafe { std::mem::zeroed() };
        if unsafe { waitid(P_ALL, 0, &raw mut about, WEXITED | WNOHANG | WNOWAIT) } != 0 {
            return;
        }
        let pid = unsafe { about.si_pid() };
        if pid == 0 || is_owned(pid) {
            return;
        }
        let mut status = 0;
        if unsafe { waitpid(pid, &raw mut status, WNOHANG) } <= 0 {
            return;
        }
    }
}

/// Whose a process is, as far as the kernel says it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Whose {
    /// Of the work: it is below the recorder.
    Work,
    /// The recorder itself, which is the parent of the work.
    Client,
    Stranger,
    /// No process has this number.
    Nobody,
}

/// Whose the process with this number is.
pub fn whose(pid: i32) -> Whose {
    let me = std::process::id().cast_signed();
    if pid == me {
        return Whose::Client;
    }
    let mut at = pid;
    for step in 0..256 {
        match process(at) {
            Some((parent, _)) if parent == me => return Whose::Work,
            Some((parent, _)) if parent > 0 => at = parent,
            Some(_) => return Whose::Stranger,
            // One above it has just ended. Its children are given to somebody, and that is told at the next look.
            None if step == 0 => return Whose::Nobody,
            None => return if process(pid).is_some() { whose_again(pid, me) } else { Whose::Nobody },
        }
    }
    Whose::Stranger
}

fn whose_again(pid: i32, me: i32) -> Whose {
    if parents(pid).last().and_then(|top| process(*top)).is_some_and(|(parent, _)| parent == me) {
        Whose::Work
    } else {
        Whose::Stranger
    }
}

/// All processes below this one.
pub fn below(first: i32) -> Vec<i32> {
    let names = std::fs::read_dir("/proc").into_iter().flatten();
    let pids = names.filter_map(|entry| entry.ok()?.file_name().to_str()?.parse::<i32>().ok());
    let all: std::collections::HashMap<i32, i32> = pids.filter_map(|pid| Some((pid, process(pid)?.0))).collect();
    let is_below = |pid: &i32| {
        let mut at = *pid;
        for _ in 0..256 {
            match all.get(&at) {
                Some(parent) if *parent == first => return true,
                Some(parent) => at = *parent,
                None => return false,
            }
        }
        false
    };
    all.keys().filter(|pid| is_below(pid)).copied().collect()
}

pub fn age_ms(t: (i64, i64)) -> i64 {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_REALTIME, &mut now) };
    (now.tv_sec - t.0) * 1000 + (now.tv_nsec - t.1) / 1_000_000
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_program_and_its_fork_have_the_same_random_bytes_and_another_program_has_not() {
        let me = std::process::id().cast_signed();
        let mut other = std::process::Command::new("/bin/sleep").arg("5").spawn().unwrap();
        let of = |pid| random_bytes(pid).unwrap();
        let pid = other.id().cast_signed();
        // Its start takes a moment: first the kernel changes the program, then it writes down the bytes.
        while link(&format!("/proc/{pid}/exe")) == link("/proc/self/exe") || random_bytes(pid).is_none() {
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        assert_ne!(of(me), of(pid));
        other.kill().unwrap();
        other.wait().unwrap();
        let fork = unsafe { fork() };
        if fork == 0 {
            unsafe { sleep(5) };
            unsafe { _exit(0) };
        }
        assert_eq!(of(me), of(fork));
        unsafe { kill(fork, SIGKILL) };
        unsafe { waitpid(fork, std::ptr::null_mut(), 0) };
    }

    #[test]
    fn a_path_is_the_same_however_it_is_written() {
        for (written, path) in [
            ("/a/b.c", "/a/b.c"),
            ("/a/.b/..c", "/a/.b/..c"),
            ("/a//b", "/a/b"),
            ("/a/./b/.", "/a/b"),
            ("//a/b/", "/a/b"),
            ("/", "/"),
            ("//", "/"),
            ("/.", "/"),
            // What `..` leads to depends on the links before it, so it stays.
            ("/a/../b", "/a/../b"),
            ("/a/..", "/a/.."),
        ] {
            assert_eq!(String::from_utf8(clean(written.as_bytes())).unwrap(), path, "{written}");
        }
    }
}
