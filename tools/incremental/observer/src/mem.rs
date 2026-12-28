//! Reads of a process that waits in a call: its memory, its working directory, its descriptors.

use crate::answer::{self, errno};
use libc::*;
use std::collections::{BTreeMap, HashSet};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::ffi::OsStringExt;
use std::path::Path;
use std::time::{Duration, Instant};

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

/// What processes can read from now on with no call that stops: the files that are open, mapped, or on their way over a socket.
#[derive(Default)]
pub struct Held {
    /// By device and inode.
    files: HashSet<(u64, u64)>,
    /// The last names of files that are mapped and were taken away.
    gone: HashSet<Vec<u8>>,
    /// Something of `/proc` is open. The kernel makes that up for each process, so nothing tells which path it was.
    has_proc: bool,
    /// Something is open that could not be asked for.
    has_unknown: bool,
}

impl Held {
    /// Whether the file at a path is one of these. `file` is its device and inode where that is known, and else what is there
    /// now, if anything is.
    pub fn has(&self, path: &[u8], file: Option<(u64, u64)>) -> bool {
        let name = path.rsplit(|byte| *byte == b'/').next().unwrap_or(path);
        if self.has_unknown || self.gone.contains(name) {
            return true;
        }
        if let Some(file) = file {
            return self.files.contains(&file);
        }
        match answer::stat(path, true) {
            Ok(there) => {
                self.files.contains(&(there.st_dev, there.st_ino))
                    || (self.has_proc && answer::is_on_proc(path, &there))
            }
            Err(_) => self.has_proc || !self.files.is_empty(),
        }
    }

    pub fn extend(&mut self, other: Self) {
        self.files.extend(other.files);
        self.gone.extend(other.gone);
        self.has_proc |= other.has_proc;
        self.has_unknown |= other.has_unknown;
    }

    /// Adds what a thread has open under this name in `/proc`.
    fn add(&mut self, path: &str) {
        match answer::stat(path.as_bytes(), true) {
            Ok(there) if there.st_mode & S_IFMT == S_IFREG => {
                self.files.insert((there.st_dev, there.st_ino));
                self.has_proc |= answer::is_on_proc(path.as_bytes(), &there);
            }
            Ok(_) | Err(ENOENT | ESRCH) => {} // no file, or closed by now
            Err(_) => self.has_unknown = true,
        }
    }

    /// Adds the files whose descriptors a message carries. `at` is where its header has the place and the length of them.
    pub fn add_sent(&mut self, tid: i32, at: u64, len: u64) {
        let mut all = vec![0; (len as usize).min(2 * PAGE)];
        let Ok(got) = read(tid, at, &mut all) else { return };
        self.has_unknown |= len as usize > all.len();
        let mut rest = &all[..got];
        // The length, the level and the kind, and then the descriptors.
        while let Some((head, _)) = rest.split_at_checked(16) {
            let size = u64::from_ne_bytes(head[..8].try_into().unwrap()) as usize;
            let kind = (&head[8..12], &head[12..16]);
            if kind == (&SOL_SOCKET.to_ne_bytes(), &SCM_RIGHTS.to_ne_bytes()) {
                for fd in rest.get(16..size.min(rest.len())).unwrap_or_default().as_chunks().0 {
                    self.add(&format!("/proc/{tid}/fd/{}", i32::from_ne_bytes(*fd)));
                }
            }
            let Some(next) = rest.get(size.max(16).next_multiple_of(8)..) else { break };
            rest = next;
        }
    }

    /// Adds the files that a thread has mapped, but not the program that it runs.
    fn add_mapped(&mut self, thread: &str, maps: &[u8]) {
        let of = |path: &[u8]| answer::stat(path, true).ok().map(|there| (there.st_dev, there.st_ino));
        let program = of(format!("{thread}/exe").as_bytes());
        let mut last: &[u8] = b"";
        for line in maps.split(|byte| *byte == b'\n') {
            // The addresses, the rights, the offset, the device, the inode, and the path after many spaces.
            let Some(path) = line.iter().position(|byte| *byte == b'/').map(|at| &line[at..]) else { continue };
            if path == last {
                continue;
            }
            last = path;
            if let Some(gone) = path.strip_suffix(b" (deleted)") {
                self.gone.extend(gone.rsplit(|byte| *byte == b'/').next().map(<[u8]>::to_vec));
            } else if let Some(file) = of(path).filter(|file| Some(*file) != program) {
                self.files.insert(file);
            }
        }
    }
}

/// How long a look waits for the calls of other threads that are not done yet.
const DONE_WITHIN: Duration = Duration::from_millis(20);

/// Whether a thread can be in the middle of a call that the recorder let go on: the kernel did not do it yet, so a file can be
/// open a moment later that is not open now.
fn is_at_a_call(thread: &str) -> bool {
    let Ok(stat) = std::fs::read_to_string(format!("{thread}/stat")) else { return false };
    let state = stat[stat.rfind(')').map_or(0, |at| at + 1)..].trim_start().chars().next().unwrap_or('X');
    // It has ended, or it is stopped, and then it waits for the tracer with a call that nobody has read yet.
    if "ZXTt".contains(state) {
        return false;
    }
    match std::fs::read_to_string(format!("{thread}/syscall")) {
        Ok(now) => match now.split_ascii_whitespace().next().map(str::parse::<c_long>) {
            Some(Ok(call)) => call >= 0 && !crate::filter::is_harmless(call),
            _ => true, // it runs, and nothing says whether inside a call
        },
        // gVisor has no such file. There a thread that sleeps is in a call that waits for something, which no look does.
        Err(error) if error.raw_os_error() == Some(ENOENT) => state != 'S',
        Err(_) => true,
    }
}

/// What these processes hold now. `looker` is the thread whose call the recorder holds at this moment. `None` where that can not
/// be said.
pub fn held(processes: &[i32], looker: i32) -> Option<Held> {
    let by = Instant::now() + DONE_WITHIN;
    let mut held = Held::default();
    let mut threads = Vec::new();
    for pid in processes {
        let Ok(tasks) = std::fs::read_dir(format!("/proc/{pid}/task")) else { continue }; // it has ended
        let tasks = tasks.filter_map(|entry| entry.ok()?.file_name().into_string().ok());
        threads.push(tasks.map(|tid| format!("/proc/{pid}/task/{tid}")).collect::<Vec<_>>());
    }
    let own = format!("/{looker}");
    for thread in threads.iter().flatten().filter(|thread| !thread.ends_with(&own)) {
        while is_at_a_call(thread) {
            if Instant::now() > by {
                return None;
            }
            std::thread::sleep(Duration::from_micros(50));
        }
    }
    for process in &threads {
        // A thread can have a table of its own (`unshare`), and the first one can have ended before the others.
        for thread in process {
            match std::fs::read_dir(format!("{thread}/fd")) {
                Ok(open) => {
                    let names = open.filter_map(|entry| entry.ok()?.file_name().into_string().ok());
                    names.for_each(|fd| held.add(&format!("{thread}/fd/{fd}")));
                }
                Err(error) if matches!(error.raw_os_error(), Some(ENOENT | ESRCH)) => {}
                Err(_) if !Path::new(&format!("{thread}/exe")).exists() => {} // it has ended
                Err(_) => return None,
            }
        }
        // They share their memory.
        let maps = |thread: &str| std::fs::read(format!("{thread}/maps")).ok().filter(|maps| !maps.is_empty());
        if let Some((thread, maps)) = process.iter().find_map(|thread| Some((thread, maps(thread)?))) {
            held.add_mapped(thread, &maps);
        }
    }
    Some(held)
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
///
/// Once the first thread of a process has ended, the kernel says that of another one only.
pub fn program(pid: i32) -> Option<(u64, u64)> {
    let of = |thread: &str| {
        let text = std::fs::read_to_string(format!("/proc/{thread}/stat")).ok()?;
        let mut words = text[text.rfind(')')? + 1..].split_ascii_whitespace().skip(19);
        let (began, stack): (u64, u64) = (words.next()?.parse().ok()?, words.nth(5)?.parse().ok()?);
        Some((began, if stack == 0 { random_bytes(thread) } else { Some(stack) }))
    };
    let (began, place) = of(&pid.to_string())?;
    let of_another = || threads(pid).find_map(|tid| of(&format!("{pid}/task/{tid}"))?.1);
    Some((began, place.or_else(of_another).unwrap_or(0)))
}

/// Where the random bytes are that the kernel gave a program at its start.
fn random_bytes(thread: &str) -> Option<u64> {
    let words = std::fs::read(format!("/proc/{thread}/auxv")).ok()?;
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

/// Every process with its parent and when it began.
type Tree = BTreeMap<i32, (i32, u64)>;

/// Every process that is there now.
fn tree() -> Tree {
    static KNOWN: std::sync::Mutex<(Option<i32>, Tree)> = std::sync::Mutex::new((None, BTreeMap::new()));
    let last = last_number(); // before the names, so that a process with a higher number is read again the next time
    let names = std::fs::read_dir("/proc").into_iter().flatten();
    let there = names.filter_map(|entry| entry.ok()?.file_name().to_str()?.parse().ok()).collect();
    let mut known = KNOWN.lock().unwrap_or_else(|held| held.into_inner());
    let all = grown(&known, last, &there, process);
    *known = (last, all.clone());
    all
}

/// The tree of these processes from an earlier one, and the last number that the kernel had given then. A process keeps its
/// parent for as long as that one is there, so only the others are read again: the new ones, those whose parent has gone, and
/// all of them where the kernel can have given their number to another one.
fn grown(
    old: &(Option<i32>, Tree),
    last: Option<i32>,
    there: &HashSet<i32>,
    read: impl Fn(i32) -> Option<(i32, u64)>,
) -> Tree {
    let (before, known) = old;
    // Every number up to this one is still whose it was.
    let same = before.filter(|before| last.is_some_and(|last| *before <= last)).unwrap_or(0);
    let is_same = |pid: &i32| *pid == 0 || (*pid <= same && there.contains(pid));
    let kept = |pid: &i32| known.get(pid).copied().filter(|(parent, _)| is_same(pid) && is_same(parent));
    there.iter().filter_map(|pid| Some((*pid, kept(pid).or_else(|| read(*pid))?))).collect()
}

/// The processes below `by`, and the orphans of the work, each with when it began. `first` is the first process of the work.
/// `is_adopted` says of a parent and of the time at which its child began, whether it only took it in.
pub fn below_or_orphan(by: i32, first: i32, is_adopted: &dyn Fn(i32, u64) -> bool) -> Vec<(i32, u64)> {
    let me = std::process::id().cast_signed();
    let all = tree();
    let is_below = |pid: i32| {
        let mut at = pid;
        for _ in 0..64 {
            match all.get(&at) {
                Some((parent, _)) if *parent == by => return true,
                // Another recorder in this program has a first process of its own.
                Some((parent, began)) if *parent == me => {
                    return at != first && !is_owned(at) && (first == -1 || !is_of_another(at, *began, first));
                }
                Some((parent, began)) if is_adopted(*parent, *began) => return true,
                Some((parent, _)) => at = *parent,
                None => return false,
            }
        }
        false
    };
    all.iter().filter(|(pid, _)| is_below(**pid)).map(|(pid, (_, began))| (*pid, *began)).collect()
}

/// One of these that began at this time or later and still runs.
pub fn started_below(by: i32, first: i32, at: u64, is_adopted: &dyn Fn(i32, u64) -> bool) -> Option<i32> {
    let all = below_or_orphan(by, first, is_adopted);
    all.into_iter().find(|(pid, began)| began + 1 >= at && !has_ended(*pid)).map(|(pid, _)| pid)
}

/// Whether a process of some work whose first process has ended can still run. It is below this one and has more filters than
/// this one has.
pub fn is_work_left() -> bool {
    let mut about: siginfo_t = unsafe { std::mem::zeroed() };
    if unsafe { waitid(P_ALL, 0, &raw mut about, WEXITED | WNOHANG | WNOWAIT) } != 0 {
        return false; // this process has no child at all
    }
    let me = std::process::id().cast_signed();
    let filters = |pid| status(pid, "Seccomp_filters");
    let own = filters(me);
    // Linux before 5.9 does not say it.
    let has_more = |pid: i32| own.is_none() || filters(pid) > own;
    below_or_orphan(-1, -1, &|_, _| false).into_iter().any(|(pid, _)| pid != me && has_more(pid))
}

fn status(pid: i32, key: &str) -> Option<i32> {
    let s = std::fs::read_to_string(format!("/proc/{pid}/status")).ok()?;
    s.lines().find_map(|l| l.strip_prefix(key)?.strip_prefix(':')?.trim().parse().ok())
}

/// The process that a thread belongs to.
pub fn group(tid: i32) -> i32 {
    status(tid, "Tgid").unwrap_or(tid)
}

/// The number that the kernel gave to a thread last. It counts up, and begins again after the highest one. `None` where nobody
/// says it: gVisor gives 0, and what some containers have in the place of `/proc/loadavg` knows only processes.
pub fn last_number() -> Option<i32> {
    static IS_TOLD: std::sync::LazyLock<bool> = std::sync::LazyLock::new(|| {
        let new = std::thread::spawn(|| unsafe { gettid() }).join();
        new.is_ok_and(|new| told().is_some_and(|last| last >= new))
    });
    fn told() -> Option<i32> {
        std::fs::read_to_string("/proc/loadavg")
            .ok()?
            .split_ascii_whitespace()
            .nth(4)?
            .parse()
            .ok()
            .filter(|last| *last > 0)
    }
    IS_TOLD.then(told).flatten()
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

/// The threads of a process. None where it has ended.
fn threads(pid: i32) -> impl Iterator<Item = i32> {
    let all = std::fs::read_dir(format!("/proc/{pid}/task")).into_iter().flatten();
    all.filter_map(|entry| entry.ok()?.file_name().to_str()?.parse().ok())
}

/// Whether a process has ended, also if its parent did not bury it yet. Its first thread can end before the others, and then
/// `/proc` says that the process is dead.
pub fn has_ended(pid: i32) -> bool {
    is_dead(pid) && threads(pid).all(is_dead)
}

/// Whether the process with this number is still the one that began then, and has not ended. Of one that has ended `/proc` still
/// says when it began until its parent buries it, but no longer which program it was.
pub fn lives(pid: i32, began: u64) -> bool {
    process(pid).is_some_and(|(_, now)| now == began) && !has_ended(pid)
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

/// Makes a process that is waited for by its own recorder. Nobody can take it for an orphan before it is known as that.
pub fn own(make: impl FnOnce() -> std::io::Result<i32>) -> std::io::Result<i32> {
    let mut owned = OWNED.lock().unwrap_or_else(|held| held.into_inner());
    let pid = make()?;
    owned.push(pid);
    Ok(pid)
}

/// Says that nobody waits for it any more.
pub fn disown(pid: i32) {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).retain(|other| *other != pid);
    let is_gone = |pid| unsafe { kill(pid, 0) } != 0 && errno() == ESRCH;
    SEEN.lock().unwrap_or_else(|held| held.into_inner()).retain(|pid, _| !is_gone(*pid));
}

/// The threads that made a call, each with when that was and with the first process of its work. A program with two recorders
/// is given the orphans of both.
static SEEN: std::sync::Mutex<BTreeMap<i32, (u64, i32)>> = std::sync::Mutex::new(BTreeMap::new());

/// Says that a thread, which makes a call now, is one of the work with this first process.
pub fn claim(tid: i32, first: i32) {
    SEEN.lock().unwrap_or_else(|held| held.into_inner()).insert(tid, (now(), first));
}

/// Whether a process that began at this time is one of another work. Where the number was used again since, it began later.
fn is_of_another(pid: i32, began: u64, first: i32) -> bool {
    let seen = SEEN.lock().unwrap_or_else(|held| held.into_inner());
    seen.get(&pid).is_some_and(|(at, of)| began <= *at && *of != first)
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
    let all = tree();
    let is_below = |pid: &i32| {
        let mut at = *pid;
        for _ in 0..256 {
            match all.get(&at) {
                Some((parent, _)) if *parent == first => return true,
                Some((parent, _)) => at = *parent,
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
    fn only_a_process_that_is_new_or_has_lost_its_parent_is_read_again() {
        let old: Tree = [(1, (0, 1)), (20, (1, 2)), (30, (20, 3)), (31, (30, 3)), (45, (1, 4))].into();
        let read = std::cell::RefCell::new(Vec::new());
        let grown = |last, there: &[i32]| {
            read.borrow_mut().clear();
            let all = grown(&(Some(40), old.clone()), last, &there.iter().copied().collect(), |pid| {
                read.borrow_mut().push(pid);
                Some((1, 9))
            });
            read.borrow_mut().sort_unstable();
            (all, read.borrow().clone())
        };
        let (all, read) = grown(Some(50), &[1, 20, 30, 31, 45, 50]);
        // 45 was made after the last number was asked for, so another one can have it now.
        assert_eq!(read, [45, 50]);
        assert_eq!((all[&31], all[&50]), ((30, 3), (1, 9)));
        let (all, read) = grown(Some(50), &[1, 20, 31]);
        assert_eq!((read, all.len()), (vec![31], 3), "its parent has gone, so somebody else has it");
        assert_eq!(grown(Some(39), &[1, 20]).1, [1, 20], "the kernel began again");
        assert_eq!(grown(None, &[1, 20]).1, [1, 20], "nobody says it");
    }

    #[test]
    fn a_program_and_its_fork_have_the_same_random_bytes_and_another_program_has_not() {
        let me = std::process::id().cast_signed();
        let mut other = std::process::Command::new("/bin/sleep").arg("5").spawn().unwrap();
        let of = |pid: i32| random_bytes(&pid.to_string()).unwrap();
        let pid = other.id().cast_signed();
        // Its start takes a moment: first the kernel changes the program, then it writes down the bytes.
        while link(&format!("/proc/{pid}/exe")) == link("/proc/self/exe") || random_bytes(&pid.to_string()).is_none() {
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
