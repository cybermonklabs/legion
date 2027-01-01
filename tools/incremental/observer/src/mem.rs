//! Reads of a process that waits in a call: its memory, its working directory, its descriptors.

use crate::answer::{errno, open, path as path_of, read_link};
use crate::looks::{self, look as look_at};
use crate::span::Files;
use crate::world::Call;
use libc::*;
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::fs::File;
use std::io::Read;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::ffi::OsStringExt;
use std::path::Path;
use std::sync::Mutex;
use std::time::{Duration, Instant};

const PAGE: usize = 4096;

/// Whether the kernel refuses `process_vm_readv` here, as the filter of a container can. It is asked once, by a read of this process's
/// own memory, which nothing but such a filter refuses. Then only a thread that is stopped can be read, by the thread that traces it.
pub fn must_peek() -> bool {
    #[cfg(test)]
    if tests::PEEKS.get() {
        return true;
    }
    static MUST: std::sync::OnceLock<bool> = std::sync::OnceLock::new();
    *MUST.get_or_init(|| {
        let (from, mut to) = (0x5ca1_ab1e_u64, 0_u64);
        let len = size_of::<u64>();
        let part = iovec { iov_base: (&raw const from).cast_mut().cast(), iov_len: len };
        let into = iovec { iov_base: (&raw mut to).cast(), iov_len: len };
        let got = unsafe { process_vm_readv(getpid(), &raw const into, 1, &raw const part, 1, 0) };
        got != len as isize || to != from
    })
}

/// Reads up to `buf.len()` bytes at `at`; fewer where the memory ends at a page boundary.
fn read(tid: i32, at: u64, buf: &mut [u8]) -> Result<usize, i32> {
    if must_peek() { peek(tid, at, buf, false) } else { copy(tid, at, buf) }
}

/// As [`read`], for a text: what comes after its zero can be missing.
fn read_text(tid: i32, at: u64, buf: &mut [u8]) -> Result<usize, i32> {
    if must_peek() { peek(tid, at, buf, true) } else { copy(tid, at, buf) }
}

const WORD: usize = size_of::<u64>();

mod counted {
    use std::cell::Cell;
    use std::hash::{DefaultHasher, Hash, Hasher};
    use std::io::Write;
    use std::sync::atomic::{AtomicU64, Ordering::Relaxed};

    const NAMES: [&str; 4] = ["path", "variable", "list-of-variables", "structure"];
    static OF: [[AtomicU64; 3]; 4] = [const { [const { AtomicU64::new(0) }; 3] }; 4];
    static LENGTHS: [AtomicU64; 33] = [const { AtomicU64::new(0) }; 33];
    static KNOWN: [AtomicU64; 3] = [const { AtomicU64::new(0) }; 3];
    static SEEN: std::sync::Mutex<Option<std::collections::HashSet<u64>>> = std::sync::Mutex::new(None);
    thread_local!(static WORDS: Cell<u64> = const { Cell::new(0) });

    pub fn word() {
        WORDS.set(WORDS.get() + 1);
    }

    /// A path that was read: whether it is a whole one, and whether the same text was read before.
    pub fn text(text: &[u8]) {
        let mut of = DefaultHasher::new();
        text.hash(&mut of);
        let is_new = SEEN.lock().unwrap().get_or_insert_default().insert(of.finish());
        KNOWN[0].fetch_add(u64::from(!is_new), Relaxed);
        KNOWN[1].fetch_add(u64::from(text.first() == Some(&b'/')), Relaxed);
        KNOWN[2].fetch_add(text.len() as u64, Relaxed);
    }

    pub struct Took(usize, std::time::Instant, u64);

    impl Took {
        pub fn new(of: usize) -> Self {
            Self(of, std::time::Instant::now(), WORDS.get())
        }
    }

    impl Drop for Took {
        fn drop(&mut self) {
            let (took, words) = (self.1.elapsed().as_nanos() as u64, WORDS.get() - self.2);
            let of = &OF[self.0];
            of[1].fetch_add(words, Relaxed);
            of[2].fetch_add(took, Relaxed);
            if self.0 == 0 {
                LENGTHS[(words as usize).min(32)].fetch_add(1, Relaxed);
            }
            if of[0].fetch_add(1, Relaxed) % 4096 == 4095 {
                says();
            }
        }
    }

    fn says() {
        let Some(at) = std::env::var_os("OBSERVER_HELD") else { return };
        let of = |which: usize| OF.iter().map(|one| one[which].load(Relaxed)).sum::<u64>();
        let mut text = format!("calls {} words {} us {}\n", of(0), of(1), of(2) / 1000);
        for (name, one) in NAMES.iter().zip(&OF) {
            let [reads, words, took] = [0, 1, 2].map(|at| one[at].load(Relaxed));
            text += &format!("{name} reads {reads} words {words} us {}\n", took / 1000);
        }
        let [known, whole, bytes] = [0, 1, 2].map(|at| KNOWN[at].load(Relaxed));
        text += &format!("paths read before {known} whole {whole} bytes {bytes}\nwords of a path:");
        for (words, many) in LENGTHS.iter().enumerate().filter(|(_, many)| many.load(Relaxed) > 0) {
            text += &format!(" {words}:{}", many.load(Relaxed));
        }
        let time = std::fs::read_to_string("/proc/self/stat").unwrap_or_default();
        let time: Vec<&str> = time.rsplit(')').next().unwrap_or("").split_whitespace().collect();
        text += &format!("\nuser {} kernel {} ticks\n", time[11], time[12]);
        if let Ok(mut file) = std::fs::File::options().create(true).append(true).open(at) {
            let _ = file.write_all(text.as_bytes());
        }
    }
}

/// Reads through `ptrace`, one word for each call. A thread that stops being readable in the middle gives an error and not the words
/// until then, since these can be less than what is there.
fn peek(tid: i32, at: u64, buf: &mut [u8], is_text: bool) -> Result<usize, i32> {
    let mut done = 0;
    while done < buf.len() {
        let from = at.checked_add(done as u64).ok_or(EFAULT)?;
        // A word at such an address never lies on two pages.
        let skip = from as usize % WORD;
        let word = match peek_word(tid, from - skip as u64) {
            Ok(word) => word,
            Err(error) => match why_not(tid, error) {
                EFAULT if done > 0 => return Ok(done),
                error => return Err(error),
            },
        };
        let len = (WORD - skip).min(buf.len() - done);
        let piece = &word[skip..skip + len];
        buf[done..done + len].copy_from_slice(piece);
        done += len;
        if is_text && piece.contains(&0) {
            break;
        }
    }
    Ok(done)
}

fn peek_word(tid: i32, at: u64) -> Result<[u8; WORD], i32> {
    counted::word();
    let mut word = [0; WORD];
    // The function of the C library gives the word itself, which can look like an error.
    let answer = unsafe { syscall(SYS_ptrace, PTRACE_PEEKDATA as c_long, tid, at, word.as_mut_ptr()) };
    if answer == 0 { Ok(word) } else { Err(errno()) }
}

/// What `process_vm_readv` would say where a peek gave this error. The kernel has one error for an address that is not there and for a
/// memory that is closed to this thread, and one for a dead thread and for a living one that this thread does not trace. The call of
/// a thread fails too at such an address, and a dead one asks nothing more, but the other two go on: they give EPERM.
fn why_not(tid: i32, error: i32) -> i32 {
    let mut error = error;
    if matches!(error, EIO | EFAULT) {
        let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
        let is_read = unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } == 0;
        // The instruction that made the call has two bytes, and is there for certain.
        let made = regs.rip.wrapping_sub(2) & !(WORD as u64 - 1);
        match if is_read { peek_word(tid, made) } else { Err(errno()) } {
            Ok(_) => return EFAULT,
            Err(other) => error = other,
        }
    }
    if error == ESRCH && (is_killed(tid) || is_ending(tid)) { ESRCH } else { EPERM }
}

/// Reads with one call, also while the thread runs.
fn copy(tid: i32, at: u64, buf: &mut [u8]) -> Result<usize, i32> {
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
    let _took = counted::Took::new(3);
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

/// What the read of one call has to do with the directory of its process. Another thread can change that before the kernel makes the
/// call.
#[derive(Default)]
pub struct Based {
    /// Whether the call goes from there.
    pub is_used: bool,
    /// The directory that counts, where it is not the one of now.
    on: Option<Vec<u8>>,
    /// The paths that the call gave, each with its address.
    pub texts: Vec<(u64, Vec<u8>)>,
    /// The directories from which it goes, by the names that they have now.
    pub from: Vec<Vec<u8>>,
}

/// A call goes from this directory, which the process holds.
pub fn goes_from(dir: &[u8]) {
    BASED.with_borrow_mut(|based| {
        based.iter_mut().filter(|based| based.on.is_none()).for_each(|based| based.from.push(dir.to_vec()));
    });
}

thread_local! {
    /// There only while this thread of the recorder reads a call.
    static BASED: RefCell<Option<Based>> = const { RefCell::new(None) };
}

/// Reads a call with `read`, and tells what of it depends on the directory of its process.
pub fn based(read: impl FnOnce()) -> Based {
    BASED.set(Some(Based::default()));
    read();
    BASED.take().unwrap_or_default()
}

/// Reads it once more, as if the process were in another directory. The call can be over by now, so the paths are given. It can come in
/// the middle of the read of another call.
pub fn based_on(on: &[u8], texts: &[(u64, Vec<u8>)], read: impl FnOnce()) {
    let other = BASED.replace(Some(Based { on: Some(on.to_vec()), texts: texts.to_vec(), ..Based::default() }));
    read();
    BASED.set(other);
}

/// A path argument, made absolute. Empty where the call gave an empty path.
/// With that, whether it ends in a slash or in `/.`, so that the kernel follows a link there, and how much of it is the
/// directory from which it goes on: nothing where the call itself gave a whole path, which says that the work knows where that
/// path is ([`crate::Ask::Place`]).
pub fn path(tid: i32, dir: i32, at: u64) -> Result<(Vec<u8>, bool, usize), i32> {
    let of_it = |based: &Based| based.texts.iter().find(|(of, _)| *of == at).map(|(_, text)| text.clone());
    let text = if let Some(known) = BASED.with_borrow(|based| based.as_ref().and_then(of_it)) {
        known
    } else {
        let text = text_at(tid, at)?;
        BASED.with_borrow_mut(|based| based.iter_mut().for_each(|based| based.texts.push((at, text.clone()))));
        text
    };
    if text.is_empty() {
        return Ok((Vec::new(), false, 0));
    }
    let follows = text.ends_with(b"/") || text.ends_with(b"/.");
    if text[0] == b'/' {
        return Ok((clean(&text), follows, 0));
    }
    let mut base = if dir == AT_FDCWD { cwd(tid)? } else { fd_path(tid, dir)? };
    let size = base.len();
    base.push(b'/');
    base.extend_from_slice(&text);
    Ok((clean(&base), follows, size))
}

fn text_at(tid: i32, at: u64) -> Result<Vec<u8>, i32> {
    let _took = counted::Took::new(0);
    let mut b = [0u8; PATH_MAX as usize];
    // Most paths are short: read one small piece first.
    let mut got = read_text(tid, at, &mut b[..256])?;
    let end = loop {
        match b[..got].iter().position(|c| *c == 0) {
            Some(i) => break i,
            None if got >= b.len() => return Err(EFAULT), // the kernel refuses it too: too long
            None => match read_text(tid, at + got as u64, &mut b[got..])? {
                0 => return Err(EFAULT),
                n => got += n,
            },
        }
    };
    counted::text(&b[..end]);
    Ok(b[..end].to_vec())
}

pub fn absolute(tid: i32, dir: i32, path: &[u8]) -> Vec<u8> {
    if path.starts_with(b"/") {
        return clean(path);
    }
    let base = if dir == AT_FDCWD { cwd(tid) } else { fd_path(tid, dir) };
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

/// What is in a file of `/proc`.
pub fn bytes_of(path: impl AsRef<Path>) -> Result<Vec<u8>, i32> {
    let path = path.as_ref();
    look_at(looks::PROCESS, path.as_os_str().as_bytes(), || all_in(path))
}

/// `/proc` says of each file that it is empty. So `std::fs::read` would ask for its size and then begin with 32 bytes.
fn all_in(path: &Path) -> std::io::Result<Vec<u8>> {
    let (mut file, mut all, mut got) = (File::open(path)?, vec![0; 4096], 0);
    loop {
        match file.read(&mut all[got..]) {
            Ok(0) => break,
            Ok(more) => got += more,
            Err(error) if error.kind() == std::io::ErrorKind::Interrupted => {}
            Err(error) => return Err(error),
        }
        if got == all.len() {
            all.resize(2 * got, 0);
        }
    }
    all.truncate(got);
    Ok(all)
}

/// What the kernel says of a process. The name of its program is in it, cut behind 15 bytes, so that half a letter can stand
/// there. That is no reason to say nothing of the process.
pub fn text_of(path: impl AsRef<Path>) -> Result<String, i32> {
    let all = bytes_of(path)?;
    Ok(String::from_utf8(all).unwrap_or_else(|half| String::from_utf8_lossy(half.as_bytes()).into_owned()))
}

fn link(p: &str) -> Result<Vec<u8>, i32> {
    read_link(p.as_bytes())
}

pub fn fd_path(tid: i32, fd: i32) -> Result<Vec<u8>, i32> {
    link(&format!("/proc/{tid}/fd/{fd}"))
}

/// The real path of the program that this thread runs, or nothing where the kernel does not say it.
pub fn exe(tid: i32) -> Vec<u8> {
    link(&format!("/proc/{tid}/exe")).unwrap_or_default()
}

/// Whether this process was forked and has not started a program since (`PF_FORKNOEXEC` of the kernel), or nothing where
/// the kernel does not say it.
pub fn is_forked_without_exec(tid: i32) -> Option<bool> {
    const PF_FORKNOEXEC: u64 = 0x40;
    let text = text_of(format!("/proc/{tid}/stat")).ok()?;
    // The name of its program comes second, and can hold anything. The flags are the ninth field.
    let flags: u64 = text[text.rfind(')')? + 1..].split_ascii_whitespace().nth(6)?.parse().ok()?;
    Some(flags & PF_FORKNOEXEC != 0)
}

/// How long a look at what is held waits for the calls of other threads.
const DONE_WITHIN: Duration = Duration::from_millis(20);
const OPENS: [c_long; 5] = [SYS_open, SYS_openat, SYS_openat2, SYS_creat, SYS_open_by_handle_at];

/// Whether a thread can be in the middle of a call that opens a file. The recorder let that call go on, so the file can be
/// open a moment from now though it is not yet.
fn is_opening(tid: i32) -> bool {
    is_in(tid, &OPENS)
}

/// Whether a thread can be in the middle of one of these calls. The recorder read it, and it has made no other one since.
pub fn is_in(tid: i32, calls: &[c_long]) -> bool {
    let Ok(stat) = text_of(format!("/proc/{tid}/stat")) else { return !is_gone(tid) };
    let Some(state) = goes_on(&stat) else { return false };
    match text_of(format!("/proc/{tid}/syscall")) {
        // Where it runs, no number is there, and nothing says whether it does so inside a call.
        Ok(now) => {
            let call = now.split_ascii_whitespace().next().and_then(|word| word.parse().ok());
            call.is_none_or(|call: c_long| calls.contains(&call))
        }
        // gVisor has no such file. There a thread that sleeps is in a call that waits for something, and to open is none.
        Err(ENOENT) => state != 'S',
        Err(_) => true,
    }
}

/// How long anybody waits for a call that the recorder let go on.
pub const MADE_WITHIN: Duration = Duration::from_secs(5);

/// A call that the recorder let go on, since somebody first asked whether the kernel is through with it.
pub struct Way {
    call: Call,
    /// When somebody first asked or last saw the thread in the call, and how long the thread had run by then.
    had: Mutex<(Instant, Option<Duration>)>,
}

impl Way {
    pub fn of(call: &Call) -> Self {
        Self { call: *call, had: Mutex::new((Instant::now(), has_run(call.tid))) }
    }

    /// Whether the kernel is through with it. Before it makes the call, the thread can have to wait long for a processor. One that runs is
    /// through once it has run for a while: no call that makes a file takes a processor for so long. But an `open` that waits until another
    /// process lets go of the file looks for that at each tick of the clock. So the while begins anew when it is seen in the call.
    pub fn is_over(&self) -> bool {
        const RUNS_FOR: Duration = Duration::from_millis(2);
        let mut had = self.had.lock().unwrap_or_else(|held| held.into_inner());
        let is_in = is_in_call(&self.call);
        if is_in == Some(true) {
            *had = (Instant::now(), has_run(self.call.tid));
        }
        let has_run_on = || match (had.1, has_run(self.call.tid)) {
            (Some(had), Some(now)) => now >= had + RUNS_FOR || now < had, // or it is another thread by now
            _ => had.0.elapsed() >= RUNS_FOR,                             // the kernel does not count it
        };
        !is_in.unwrap_or_else(|| !has_run_on())
    }
}

/// Waits until the kernel is through with a call that the recorder let go on.
pub fn until_made(call: &Call) {
    let (way, began) = (Way::of(call), Instant::now());
    while !way.is_over() && began.elapsed() < MADE_WITHIN {
        std::thread::sleep(Duration::from_micros(200));
    }
}

/// Whether a thread is in this very call. `None` where it runs or waits for a processor, since then the kernel says nothing about a call.
fn is_in_call(call: &Call) -> Option<bool> {
    if text_of(format!("/proc/{}/stat", call.tid)).map_or_else(|_| is_gone(call.tid), |stat| goes_on(&stat).is_none()) {
        return Some(false);
    }
    let text = text_of(format!("/proc/{}/syscall", call.tid)).ok()?;
    let mut words = text.split_ascii_whitespace();
    let number: i32 = words.next()?.parse().ok()?;
    let args = words.take(6).map(|word| u64::from_str_radix(word.trim_start_matches("0x"), 16).ok());
    Some(number == call.nr && args.eq(call.args.map(Some)))
}

/// How long a thread has had a processor until now.
fn has_run(tid: i32) -> Option<Duration> {
    #[cfg(test)]
    if !tests::is_counted(tid) {
        return None;
    }
    let text = text_of(format!("/proc/{tid}/schedstat")).ok()?;
    text.split_ascii_whitespace().next()?.parse().ok().map(Duration::from_nanos)
}

/// The state of a thread that can be in the middle of a call. `None` where it has ended or is ending, and where it is stopped: then it waits
/// for the tracer behind its call, or with one that nobody has read yet.
fn goes_on(stat: &str) -> Option<char> {
    let state = stat[stat.rfind(')').map_or(0, |at| at + 1)..].trim_start().chars().next()?;
    (!"ZXTt".contains(state) && state_in(stat).is_none_or(|end| !end.is_near)).then_some(state)
}

/// Adds the regular file at a name in `/proc/<tid>/fd`. `None` where nobody can tell which one it is.
fn add_open(name: &Path, held: &mut Files) -> Option<()> {
    use std::os::unix::fs::MetadataExt;
    match look_at(looks::PLACE, name.as_os_str().as_bytes(), || std::fs::metadata(name)) {
        Ok(there) if !there.is_file() => {}
        // It is another file for each who looks.
        Ok(_) if read_link(name.as_os_str().as_bytes()).is_ok_and(|to| to.starts_with(b"/proc/")) => return None,
        Ok(there) => drop(held.insert((there.dev(), there.ino()))),
        // The process goes on meanwhile, so one can be closed by now.
        Err(ENOENT | ESRCH) => {}
        Err(_) => return None,
    }
    Some(())
}

/// Adds the files that a process has mapped, but not the program that it runs. `None` where one has no name any more.
fn add_mapped(tid: i32, maps: &[u8], held: &mut Files) -> Option<()> {
    let program = link(&format!("/proc/{tid}/exe")).unwrap_or_default();
    let mut last: &[u8] = b"";
    for line in maps.split(|byte| *byte == b'\n') {
        // The addresses, the rights, the offset, the device, the inode, and after some spaces the path.
        let Some(path) = line.iter().position(|byte| *byte == b'/').map(|at| &line[at..]) else { continue };
        if path == last || path == program {
            continue;
        }
        last = path;
        // The kernel names so what is memory and no file.
        let is_memory = || path == b"/dev/zero (deleted)" || path.starts_with(b"/memfd:") || path.starts_with(b"/SYSV");
        match crate::answer::stat(path, true) {
            Ok(there) if there.st_mode & S_IFMT == S_IFREG => drop(held.insert((there.st_dev, there.st_ino))),
            Ok(_) => {}
            Err(_) if is_memory() => {}
            Err(_) => return None,
        }
    }
    Some(())
}

/// Adds what one process holds.
fn add_held(pid: i32, by: Instant, held: &mut Files) -> Option<()> {
    let threads = threads(pid)?;
    for tid in &threads {
        while is_opening(*tid) {
            if Instant::now() > by {
                return None;
            }
            std::thread::sleep(Duration::from_micros(50));
        }
    }
    // A thread can have a table of its own, and the first one can have ended before the others.
    for tid in &threads {
        let dir = format!("/proc/{pid}/task/{tid}/fd");
        match entries(&dir) {
            Ok(names) => {
                for name in names {
                    add_open(&Path::new(&dir).join(name), held)?;
                }
            }
            Err(_) if is_ending(*tid) => {}
            Err(_) => return None,
        }
    }
    // Their memory is one, and a thread that has ended says nothing of it.
    let maps = |tid: &i32| {
        let maps = bytes_of(format!("/proc/{pid}/task/{tid}/maps")).ok();
        maps.filter(|maps| !maps.is_empty()).map(|maps| (*tid, maps))
    };
    match threads.iter().find_map(maps) {
        Some((tid, maps)) => add_mapped(tid, &maps, held),
        None => is_over(pid).then_some(()),
    }
}

/// Whose files are looked at ([`held`]).
pub struct Holders {
    /// These processes with all below them, and so are these, but there without those of `others`.
    pub own: Vec<i32>,
    pub around: Vec<i32>,
    pub others: Vec<i32>,
}

/// The regular files that these processes hold, by device and inode: a read of one of them does not stop. `None` where nobody
/// can tell.
pub fn held(of: &Holders) -> Option<Files> {
    let by = Instant::now() + DONE_WITHIN;
    let (mut held, mut seen) = (Files::new(), HashSet::new());
    loop {
        let all = tree()?;
        let counts = |pid: i32| {
            let mut is_others = false;
            up(&all, pid, |at, _, _| {
                is_others |= of.others.contains(&at);
                if of.own.contains(&at) { Some(true) } else { of.around.contains(&at).then_some(!is_others) }
            })
        };
        // One that came in the meantime has what it holds from the one that made it.
        let new: Vec<i32> = all.keys().copied().filter(|pid| !seen.contains(pid) && counts(*pid)).collect();
        if new.is_empty() {
            return Some(held);
        }
        for pid in new {
            add_held(pid, by, &mut held)?;
            seen.insert(pid);
        }
    }
}

/// The regular files whose descriptors a message carries: until somebody takes it, only the message holds them. `at` is where
/// the parts are that say so. `None` where nobody can tell.
pub fn sent(tid: i32, at: u64, len: u64) -> Option<Files> {
    let mut all = vec![0; usize::try_from(len).ok().filter(|len| *len <= 2 * PAGE)?];
    if read(tid, at, &mut all).ok()? < all.len() {
        return None;
    }
    let mut rest = &all[..];
    let mut held = Files::new();
    // Each has its length, its level and its kind, and then the descriptors.
    while let Some((head, _)) = rest.split_at_checked(16) {
        let word = |at: usize| c_int::from_ne_bytes(head[at..at + 4].try_into().unwrap());
        let size = u64::from_ne_bytes(head[..8].try_into().unwrap()) as usize;
        if (word(8), word(12)) == (SOL_SOCKET, SCM_RIGHTS) {
            for fd in rest.get(16..size.min(rest.len())).unwrap_or_default().as_chunks().0 {
                let fd = c_int::from_ne_bytes(*fd);
                add_open(Path::new(&format!("/proc/{tid}/fd/{fd}")), &mut held)?;
            }
        }
        let Some(next) = rest.get(size.max(16).next_multiple_of(8)..) else { break };
        rest = next;
    }
    Some(held)
}

/// A link of a process in /proc: `cwd`, `root`, `exe`, `fd/N`.
pub fn proc_link(pid: i32, what: &[u8]) -> Result<Vec<u8>, i32> {
    link(&format!("/proc/{pid}/{}", String::from_utf8_lossy(what)))
}

pub fn cwd(tid: i32) -> Result<Vec<u8>, i32> {
    let on = BASED.with_borrow_mut(|based| {
        let based = based.as_mut()?;
        based.is_used = true;
        based.on.clone()
    });
    on.map_or_else(|| proc_link(tid, b"cwd"), Ok)
}

/// Whether two threads have one directory, so that each changes it for the other one. `can` counts where the kernel does not say.
pub fn have_one_directory(one: i32, other: i32, can: bool) -> bool {
    const KCMP_FS: c_int = 3;
    match unsafe { syscall(SYS_kcmp, one, other, KCMP_FS, 0, 0) } {
        -1 => can || group(one) == group(other),
        differs => differs == 0,
    }
}

pub fn realpath(p: &[u8]) -> Option<Vec<u8>> {
    look_at(looks::TARGET, p, || std::fs::canonicalize(path_of(p))).ok().map(|p| p.into_os_string().into_vec())
}

/// Where a link points.
pub fn link_text(p: &[u8]) -> Option<Vec<u8>> {
    read_link(p).ok()
}

/// Where a chain of links that ends at nothing ends.
pub fn link_end(p: &[u8]) -> Vec<u8> {
    let mut at = p.to_vec();
    for _ in 0..40 {
        let Ok(to) = read_link(&at) else { break };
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
    let read = || {
        let f = std::fs::File::options().read(true).custom_flags(O_NONBLOCK).open(path_of(p))?;
        if !f.metadata()?.is_file() {
            return Ok(None);
        }
        let mut b = Vec::with_capacity(PAGE);
        f.take(PAGE as u64).read_to_end(&mut b)?;
        Ok(Some(b))
    };
    look_at(looks::BYTES, p, read).ok().flatten()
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
            let f = open(p).map_err(|_| ())?;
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
    shares_our_network(tid) == Ok(true)
}

/// The same, with the error where nobody can tell.
pub fn shares_our_network(tid: i32) -> Result<bool, i32> {
    Ok(link("/proc/self/ns/net")? == link(&format!("/proc/{tid}/ns/net"))?)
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
    seen(pid).ok().flatten()
}

/// As [`process`]. `None` where no process has the number, or where `/proc` hides the one that has it. An error where the
/// recorder could not look, as without a descriptor: that says nothing of the process.
fn seen(pid: i32) -> Result<Option<(i32, u64)>, i32> {
    let text = match text_of(format!("/proc/{pid}/stat")) {
        Ok(text) => text,
        Err(error) => {
            return match error {
                ENOENT | ESRCH | EPERM | EACCES => Ok(None),
                error => Err(error),
            };
        }
    };
    // The name of its program comes second, and can hold anything.
    let mut words = text[text.rfind(')').ok_or(EIO)? + 1..].split_ascii_whitespace().skip(1);
    let mut number = |skip: usize| words.nth(skip).and_then(|word| word.parse::<u64>().ok()).ok_or(EIO);
    Ok(Some((number(0)? as i32, number(17)?)))
}

/// When a process began, and where the stack of its program begins: 0 where nobody says it, as of one that has ended.
/// Once the first thread of a process has ended, only another one says it.
pub fn program(pid: i32) -> Option<(u64, u64)> {
    look(pid).map(|(_, now)| now)
}

/// The parent of a process, and what [`program`] says of it, in one look.
pub fn look(pid: i32) -> Option<(i32, (u64, u64))> {
    let of = |thread: &str| {
        let text = text_of(format!("/proc/{thread}/stat")).ok()?;
        let mut words = text[text.rfind(')')? + 1..].split_ascii_whitespace().skip(1);
        let parent: i32 = words.next()?.parse().ok()?;
        Some((parent, (words.nth(17)?.parse().ok()?, words.nth(5)?.parse().ok()?)))
    };
    let (parent, (began, stack)): (_, (_, u64)) = of(&pid.to_string())?;
    let another = |tid| of(&format!("{pid}/task/{tid}")).map(|(_, (_, stack))| stack).filter(|stack| *stack != 0);
    let stack = if stack == 0 { threads(pid).into_iter().flatten().find_map(another).unwrap_or(0) } else { stack };
    Some((parent, (began, stack)))
}

/// The time now, as [`process`] gives it.
pub fn now() -> u64 {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_BOOTTIME, &raw mut now) };
    let ticks = unsafe { sysconf(_SC_CLK_TCK) }.max(1).unsigned_abs();
    now.tv_sec.unsigned_abs() * ticks + now.tv_nsec.unsigned_abs() * ticks / 1_000_000_000
}

/// The time by the clock that goes on in ticks of the kernel and costs no call.
pub fn tick() -> (i64, i64) {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_MONOTONIC_COARSE, &raw mut now) };
    (now.tv_sec, now.tv_nsec)
}

// How often this thread looked at every process.
#[cfg(test)]
thread_local!(static LISTS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) });

/// Every process that is there now, with its parent and when it began. `None` where the recorder could not look at each.
fn tree() -> Option<HashMap<i32, (i32, u64)>> {
    #[cfg(test)]
    LISTS.set(LISTS.get() + 1);
    let mut all = HashMap::new();
    for name in entries("/proc").ok()? {
        if let Some(pid) = name.to_str().and_then(|name| name.parse().ok())
            && let Some(one) = seen(pid).ok()?
        {
            all.insert(pid, one);
        }
    }
    Some(all)
}

/// Goes from a process up to those above it, until `ask` says something of one of them, given its parent and when it began.
fn up(all: &HashMap<i32, (i32, u64)>, pid: i32, mut ask: impl FnMut(i32, i32, u64) -> Option<bool>) -> bool {
    let mut at = pid;
    for _ in 0..256 {
        let Some((parent, began)) = all.get(&at) else { return false };
        if let Some(said) = ask(at, *parent, *began) {
            return said;
        }
        at = *parent;
    }
    false
}

/// Which processes are orphans of one unit or family.
pub struct Orphans<'a> {
    /// The first process of the work.
    pub first: i32,
    /// Says of a parent and of the time at which its child began, whether it only took it in.
    pub is_adopted: &'a dyn Fn(i32, u64) -> bool,
    /// Says of an orphan that somebody else made it.
    pub is_others: &'a dyn Fn(i32) -> bool,
}

impl Orphans<'_> {
    /// Whether this process is one of them. `None` where it is no orphan.
    fn has(&self, pid: i32, parent: i32, began: u64) -> Option<bool> {
        if parent == std::process::id().cast_signed() {
            // Another recorder in this program has a first process of its own.
            Some(pid != self.first && !is_owned(pid) && !is_beside(pid) && !(self.is_others)(pid))
        } else {
            (self.is_adopted)(parent, began).then(|| !(self.is_others)(pid))
        }
    }

    /// `None` where nobody can tell.
    pub fn all(&self) -> Option<Vec<i32>> {
        let all = tree()?;
        let own = all.iter().filter(|(pid, (parent, began))| self.has(**pid, *parent, *began) == Some(true));
        Some(own.map(|(pid, _)| *pid).collect())
    }
}

/// The processes that began at this time or later and still can do something, below `by`, or as one of these orphans, with when
/// each began. `None` where nobody can tell.
pub fn started_below(by: i32, at: u64, orphans: &Orphans) -> Option<Vec<(i32, u64)>> {
    let all = tree()?;
    // None where one above it has ended by now. It has another parent then, and what was said of that one says nothing.
    let is_below = |pid: i32, look: &dyn Fn(i32) -> Option<(i32, u64)>| {
        let mut at = pid;
        for _ in 0..256 {
            let Some((parent, began)) = look(at) else {
                return if is_gone(at) { None } else { Some(false) }; // `/proc` can hide one that is there
            };
            if parent == by || parent == 0 {
                return Some(parent == by);
            }
            if let Some(is_one) = orphans.has(at, parent, began) {
                return (!is_one || at == pid || !is_over(at)).then_some(is_one);
            }
            at = parent;
        }
        None
    };
    let is_left = |pid: i32| {
        // The first look is one at all of them.
        let mut is_one = is_below(pid, &|one| all.get(&one).copied().or_else(|| process(one)));
        for _ in 0..64 {
            if is_one.is_some() || is_over(pid) {
                break;
            }
            std::thread::yield_now();
            is_one = is_below(pid, &process);
        }
        is_one.unwrap_or(true) && !is_over(pid)
    };
    let new = all.iter().map(|(pid, (_, began))| (*pid, *began)).filter(|(_, began)| began + 1 >= at);
    Some(new.filter(|(pid, _)| is_left(*pid)).collect())
}

/// How many filters a process has, also one that has ended and that nobody has buried. None where the kernel does not say it.
fn filters(pid: i32) -> Option<i32> {
    status(pid, "Seccomp_filters")
}

/// Whether the program that uses the recorder started this child itself, beside any work: it has no filter that this process has
/// not. A child that sets up a filter of its own can not be told from an orphan.
fn is_beside(pid: i32) -> bool {
    let own = filters(std::process::id().cast_signed());
    filters(pid).zip(own).is_some_and(|(it, own)| it <= own)
}

/// A set of signals that the kernel says of a thread, with the lowest bit for signal 1.
pub fn signals(tid: i32, key: &str) -> Option<u64> {
    set_in(&text_of(format!("/proc/{tid}/status")).ok()?, key)
}

/// As [`signals`], in what the kernel said of the thread.
pub fn set_in(text: &str, key: &str) -> Option<u64> {
    let line = text.lines().find_map(|line| line.strip_prefix(key)?.strip_prefix(':'))?;
    u64::from_str_radix(line.trim(), 16).ok()
}

/// Whether this thread may take a port that not everybody may take (`CAP_NET_BIND_SERVICE`).
pub fn may_take_any_port(tid: i32) -> bool {
    signals(tid, "CapEff").is_none_or(|all| all & 1 << 10 != 0)
}

pub fn status(pid: i32, key: &str) -> Option<i32> {
    let s = text_of(format!("/proc/{pid}/status")).ok()?;
    s.lines().find_map(|l| l.strip_prefix(key)?.strip_prefix(':')?.trim().parse().ok())
}

/// Whether this thread may do less with files than this process may, so that it can be refused where this one is not. One
/// that has no capability has nothing that a program below it could give away.
pub fn may_less(tid: i32) -> bool {
    static ME: std::sync::LazyLock<Option<(String, bool)>> = std::sync::LazyLock::new(|| who("self"));
    match &*ME {
        Some((_, false)) => false,
        Some((me, true)) => who(&tid.to_string()).is_none_or(|(it, _)| it != *me) && !is_ending(tid),
        None => true,
    }
}

/// By what the kernel tells what a thread may do with files, and whether it has any capability.
fn who(it: &str) -> Option<(String, bool)> {
    let status = text_of(format!("/proc/{it}/status")).ok()?;
    let mut said: Vec<&str> = status
        .lines()
        .filter(|line| ["Uid:", "Gid:", "Groups:", "CapEff:"].iter().any(|one| line.starts_with(one)))
        .collect();
    let has_any =
        said.iter().any(|line| line.strip_prefix("CapEff:").is_some_and(|all| all.trim().bytes().any(|b| b != b'0')));
    let space = link(&format!("/proc/{it}/ns/user")).ok()?;
    said.push(std::str::from_utf8(&space).ok()?);
    Some((said.join("; "), has_any))
}

/// The process that a thread belongs to.
pub fn group(tid: i32) -> i32 {
    status(tid, "Tgid").unwrap_or(tid)
}

/// Whether this thread is one of this process now, and not of another one that got its number. It is false also where nobody
/// may know it.
pub fn is_of(tid: i32, pid: i32) -> bool {
    unsafe { syscall(SYS_tgkill, pid, tid, 0) == 0 }
}

/// The thread's process and every process above it, up to and without the recorder, each with what [`program`] says of it.
/// [`crate::ends`] keeps the same.
pub fn parents(tid: i32) -> Vec<(i32, Option<(u64, u64)>)> {
    let me = std::process::id() as i32;
    let mut chain = Vec::new();
    let mut at = group(tid);
    while at > 1 && at != me && chain.len() < 64 {
        let now = look(at);
        chain.push((at, now.map(|(_, now)| now)));
        match now {
            Some((up, _)) => at = up,
            None => break,
        }
    }
    chain
}

/// The names in a directory of `/proc`.
pub fn entries(dir: &str) -> Result<Vec<std::ffi::OsString>, i32> {
    let names = || std::fs::read_dir(dir)?.map(|entry| Ok(entry?.file_name())).collect();
    look_at(looks::PROCESS, dir.as_bytes(), names)
}

/// The threads of a process: no thread where it has ended and is buried, and `None` where nobody can tell.
pub fn threads(pid: i32) -> Option<Vec<i32>> {
    match entries(&format!("/proc/{pid}/task")) {
        Ok(all) => Some(all.iter().filter_map(|name| name.to_str()?.parse().ok()).collect()),
        Err(_) => is_gone(pid).then(Vec::new),
    }
}

/// Whether a process has ended, also where nobody has buried it yet. Its first thread can end before the others.
pub fn has_ended(pid: i32) -> bool {
    is_dead(pid) && all_of(pid, is_dead)
}

/// Whether the process that had this number at that time does nothing any more. Another one can have it by now.
pub fn is_over_since(pid: i32, at: u64) -> bool {
    is_over(pid) || process(pid).map_or_else(|| is_gone(pid), |(_, began)| began > at)
}

/// Whether a process does nothing any more: each thread of it has ended or is ending ([`is_ending`]).
pub fn is_over(pid: i32) -> bool {
    is_ending(pid) && all_of(pid, is_ending)
}

/// Whether this is so of each thread of a process. Where nobody can list them it is not.
fn all_of(pid: i32, is_so: fn(i32) -> bool) -> bool {
    threads(pid).is_some_and(|all| all.into_iter().all(is_so))
}

/// Whether a thread has ended, also where nobody has buried it yet.
pub fn is_dead(tid: i32) -> bool {
    end_of(tid).is_there
}

/// Whether a thread has ended, or is ending and so makes no call any more. By then the kernel can have taken its memory and its
/// directory from it, so that a look at it says nothing of what it was.
pub fn is_ending(tid: i32) -> bool {
    let end = end_of(tid);
    end.is_there || end.is_near
}

/// Whether a signal has ended this thread or is about to, so that it makes no call that it had not begun when that came. One that ended by
/// itself was not killed, and of one that is buried this says nothing.
///
/// The kernel takes the kill off the thread just before it marks that as killed, and one look sees the mark first and the kill after it.
/// So it takes two.
pub fn is_killed(tid: i32) -> bool {
    (0..2).any(|_| end_of(tid).is_kill)
}

/// How far a thread is on the way to its end.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
struct End {
    is_there: bool,
    is_near: bool,
    /// A signal ends it.
    is_kill: bool,
}

fn end_of(tid: i32) -> End {
    match text_of(format!("/proc/{tid}/stat")) {
        Ok(text) => state_in(&text).unwrap_or_default(),
        // Nothing is there of one that is buried. Any other reason not to see it is none to call it ended.
        Err(_) => {
            let is_gone = is_gone(tid);
            End { is_there: is_gone, is_near: is_gone, is_kill: false }
        }
    }
}

fn state_in(text: &str) -> Option<End> {
    const PF_EXITING: u64 = 4;
    const PF_SIGNALED: u64 = 0x400;
    const KILL: u64 = 1 << (SIGKILL - 1);
    // The name of its program comes before that, and can hold anything.
    let mut words = text[text.rfind(')')? + 1..].split_ascii_whitespace();
    let is_there = matches!(words.next()?, "Z" | "X");
    let flags = words.nth(5)?.parse::<u64>().ok()?;
    let has_kill = words.nth(21)?.parse::<u64>().ok()? & KILL != 0;
    Some(End { is_there, is_near: flags & PF_EXITING != 0, is_kill: flags & PF_SIGNALED != 0 || has_kill })
}

/// Whether the kernel has no such thread any more. It says so itself, since `/proc` can hide a thread that is there.
pub fn is_gone(tid: i32) -> bool {
    unsafe { syscall(SYS_tkill, tid, 0) == -1 && errno() == ESRCH }
}

/// For a test here that starts a process, and one that counts who has a socket: until its program starts, the new process
/// has all that is open in this one.
#[cfg(test)]
pub static STARTS: std::sync::Mutex<()> = std::sync::Mutex::new(());

/// The processes that a [`crate::Watched`] waits for itself. Nothing else may bury one of them: two recorders can run in
/// one process, and each has to hear how its own work ended.
static OWNED: std::sync::Mutex<Vec<i32>> = std::sync::Mutex::new(Vec::new());

/// Makes a process that its own recorder waits for. Nobody can take it for an orphan before it is known as that.
pub fn own(make: impl FnOnce() -> std::io::Result<i32>) -> std::io::Result<i32> {
    let mut owned = OWNED.lock().unwrap_or_else(|held| held.into_inner());
    let pid = make()?;
    owned.push(pid);
    Ok(pid)
}

/// How a process ended that somebody waits for, where the guard heard of it first.
static ENDED: std::sync::Mutex<Vec<(i32, i32)>> = std::sync::Mutex::new(Vec::new());

/// The guard heard how a process ended, and nobody else can hear it any more.
pub fn heard(pid: i32, status: i32) {
    if is_owned(pid) {
        ENDED.lock().unwrap_or_else(|held| held.into_inner()).push((pid, status));
    }
}

/// What the guard heard of the end of a process. It is told once.
pub fn ended(pid: i32) -> Option<i32> {
    let mut all = ENDED.lock().unwrap_or_else(|held| held.into_inner());
    all.iter().position(|(one, _)| *one == pid).map(|at| all.swap_remove(at).1)
}

/// Says that nobody waits for it any more.
pub fn disown(pid: i32) {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).retain(|other| *other != pid);
}

/// The processes that made a call, by their number and when they began, with the recorder that heard it. The kernel gives the
/// orphans of all works to this one program, and only this says whose one is.
///
/// A process can live without a call. It has the memory of its maker, whose call for it was heard, and the kernel picks the
/// place of the stack anew for each program. So `stacks` has these places, each with the recorders that heard it.
struct AllHeard {
    /// The recorders that there are now.
    recorders: BTreeSet<usize>,
    processes: BTreeMap<(i32, u64), usize>,
    stacks: BTreeMap<u64, BTreeSet<usize>>,
}

static HEARD: std::sync::Mutex<AllHeard> =
    std::sync::Mutex::new(AllHeard { recorders: BTreeSet::new(), processes: BTreeMap::new(), stacks: BTreeMap::new() });

impl AllHeard {
    /// No program is this recorder's any more.
    fn forget(&mut self, me: usize) {
        self.stacks.retain(|_, who| {
            who.remove(&me);
            !who.is_empty()
        });
    }

    fn is_anothers(&self, me: usize, pid: i32, (began, stack): (u64, u64)) -> bool {
        match self.processes.get(&(pid, began)) {
            Some(who) => *who != me,
            None => self.stacks.get(&stack).is_some_and(|all| !all.contains(&me)),
        }
    }
}

/// What one recorder of this program heard.
pub struct Heard {
    me: usize,
    /// The kernel said that no process of its work is left.
    is_over: bool,
}

impl Default for Heard {
    fn default() -> Self {
        static NEXT: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
        let me = NEXT.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        Self::all().recorders.insert(me);
        Self { me, is_over: false }
    }
}

impl Heard {
    fn all() -> std::sync::MutexGuard<'static, AllHeard> {
        HEARD.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// This process made a call here. `now` is when it began, and where the stack of its program begins or 0
    /// ([`program`]).
    pub fn hears(&self, pid: i32, (began, stack): (u64, u64)) {
        let mut all = Self::all();
        all.processes.insert((pid, began), self.me);
        if stack != 0 {
            all.stacks.entry(stack).or_default().insert(self.me);
        }
    }

    /// Whether this process is of the work of another recorder of this program.
    pub fn is_anothers(&self, pid: i32, now: (u64, u64)) -> bool {
        Self::all().is_anothers(self.me, pid, now)
    }

    /// No process of its work is left, so none has to be looked for when this recorder goes.
    pub fn is_over(&mut self) {
        self.is_over = true;
    }
}

/// A process can outlive the recorder of its work, and is no other recorder's then either. So those stay that still run.
impl Drop for Heard {
    fn drop(&mut self) {
        {
            let mut all = Self::all();
            all.recorders.remove(&self.me);
            if all.recorders.is_empty() {
                all.processes.clear();
                all.stacks.clear();
                return;
            }
            if self.is_over {
                all.processes.retain(|_, who| *who != self.me);
                all.forget(self.me);
                return;
            }
        }
        // Without the lock, since this reads of each process below this program.
        let here = below(std::process::id().cast_signed()).into_iter();
        let here: BTreeMap<i32, (u64, u64)> = here.filter_map(|pid| Some((pid, program(pid)?))).collect();
        let mut all = Self::all();
        let AllHeard { recorders, processes, stacks } = &mut *all;
        for (pid, (began, stack)) in &here {
            if stacks.get(stack).is_some_and(|who| who.iter().eq([&self.me])) {
                processes.entry((*pid, *began)).or_insert(self.me);
            }
        }
        let runs = |(pid, began): &(i32, u64)| here.get(pid).is_some_and(|now| now.0 == *began);
        processes.retain(|one, who| recorders.contains(who) || runs(one));
        all.forget(self.me);
    }
}

pub fn is_owned(pid: i32) -> bool {
    OWNED.lock().unwrap_or_else(|held| held.into_inner()).contains(&pid)
}

/// Buries the orphans of the work, which this process is given (`PR_SET_CHILD_SUBREAPER`). Without this the chain of
/// parents breaks, and a process that nobody buried still holds the filter. The end of any other child is left for the program
/// that started it.
pub fn bury() {
    let me = std::process::id().cast_signed();
    let is_ours = |pid: i32| !is_owned(pid) && filters(pid) > filters(me) && has_ended(pid);
    loop {
        // Looks without taking anything. Mostly nobody has ended.
        let mut about: siginfo_t = unsafe { std::mem::zeroed() };
        let is_any = unsafe { waitid(P_ALL, 0, &raw mut about, WEXITED | WNOHANG | WNOWAIT) } == 0;
        if !is_any || unsafe { about.si_pid() } == 0 {
            return;
        }
        // Mostly the one that the kernel names is of the work: then it is buried without a look at all of /proc, whose cost
        // grows with the processes of the machine.
        let named = unsafe { about.si_pid() };
        if is_ours(named) && unsafe { waitpid(named, std::ptr::null_mut(), WNOHANG) } > 0 {
            continue;
        }
        let ended = tree().unwrap_or_default().into_iter().filter(|(pid, (parent, _))| *parent == me && is_ours(*pid));
        let buried = ended.filter(|(pid, _)| unsafe { waitpid(*pid, std::ptr::null_mut(), WNOHANG) } > 0).count();
        if buried == 0 {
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
    /// No process has this number, or `/proc` hides the one that has it.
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
        match seen(at) {
            Ok(Some((parent, _))) if parent == me => return Whose::Work,
            Ok(Some((parent, _))) if parent > 0 => at = parent,
            // The recorder could not look, so nobody knows that it is of the work.
            Ok(Some(_)) | Err(_) => return Whose::Stranger,
            // One above it has just ended. Its children are given to somebody, and that is told at the next look.
            Ok(None) if step == 0 => return Whose::Nobody,
            Ok(None) => return if process(pid).is_some() { whose_again(pid, me) } else { Whose::Nobody },
        }
    }
    Whose::Stranger
}

fn whose_again(pid: i32, me: i32) -> Whose {
    if parents(pid).last().and_then(|(top, _)| process(*top)).is_some_and(|(parent, _)| parent == me) {
        Whose::Work
    } else {
        Whose::Stranger
    }
}

/// The path of each file that a process has mapped. `None` where nobody says it.
pub fn mapped(pid: i32) -> Option<Vec<Vec<u8>>> {
    let map = bytes_of(format!("/proc/{pid}/maps")).ok()?;
    // `start-end rights offset device inode`, and the path after more than one space.
    let paths = map.split(|byte| *byte == b'\n').filter_map(|line| line.splitn(6, |byte| *byte == b' ').nth(5));
    Some(paths.map(|path| path.trim_ascii_start().to_vec()).collect())
}

/// The path of the C library where a text at this address of a process stands in its file, and the process cannot have written
/// it. So the library itself made the call that has it. One that is part of the program's own file is not told from the program.
pub fn libc_at(tid: i32, at: u64) -> Option<Vec<u8>> {
    let map = bytes_of(format!("/proc/{tid}/maps")).ok()?;
    let number = |word: &[u8]| u64::from_str_radix(std::str::from_utf8(word).ok()?, 16).ok();
    let line = map.split(|byte| *byte == b'\n').find(|line| {
        let mut ends = line.split(|byte| b"- ".contains(byte)).map(number);
        matches!((ends.next(), ends.next()), (Some(Some(from)), Some(Some(to))) if (from..to).contains(&at))
    })?;
    // `start-end rights offset device inode`, and the path after more than one space.
    let words: Vec<&[u8]> = line.splitn(6, |byte| *byte == b' ').collect();
    let [_, rights, _, _, _, path] = words[..] else { return None };
    let (path, name) = (path.trim_ascii_start(), path.rsplit(|byte| *byte == b'/').next()?);
    let is_libc = !rights.contains(&b'w') && (name.starts_with(b"libc.so") || name.starts_with(b"libc-"));
    is_libc.then(|| path.to_vec())
}

/// The variables with which a program is started, each as `NAME=value`.
pub fn variables(tid: i32, at: u64) -> Result<Vec<Vec<u8>>, i32> {
    let (mut all, mut at) = (Vec::new(), at);
    // The kernel takes none at all for an empty list.
    while at != 0 {
        let mut list = [0u8; 512];
        let took = counted::Took::new(2);
        let got = read(tid, at, &mut list)? / 8 * 8;
        drop(took);
        if got == 0 {
            return Err(EFAULT);
        }
        for one in list[..got].as_chunks::<8>().0 {
            match u64::from_ne_bytes(*one) {
                0 => return Ok(all),
                one => all.push(text(tid, one)?),
            }
        }
        at += got as u64;
    }
    Ok(all)
}

/// A text with a zero at its end. The kernel starts no program with a longer one than 32 pages.
fn text(tid: i32, at: u64) -> Result<Vec<u8>, i32> {
    let _took = counted::Took::new(1);
    let (mut all, mut piece) = (Vec::new(), [0u8; PAGE]);
    // Most are short.
    let mut len = 256;
    while all.len() <= 32 * PAGE {
        let got = read_text(tid, at + all.len() as u64, &mut piece[..len])?;
        if let Some(end) = piece[..got].iter().position(|byte| *byte == 0) {
            all.extend_from_slice(&piece[..end]);
            return Ok(all);
        }
        if got == 0 {
            return Err(EFAULT);
        }
        all.extend_from_slice(&piece[..got]);
        len = PAGE;
    }
    Err(E2BIG)
}

/// The file of the program that this thread is, by its real path. The kernel says so when the file is gone.
pub fn runs(tid: i32) -> Option<Vec<u8>> {
    link(&format!("/proc/{tid}/exe")).ok()
}

/// All processes below this one.
pub fn below(first: i32) -> Vec<i32> {
    let all = tree().unwrap_or_default();
    let is_below = |pid: &i32| up(&all, *pid, |_, parent, _| (parent == first).then_some(true));
    all.keys().filter(|pid| is_below(pid)).copied().collect()
}

/// How long ago this time of a file was at least. One without nanoseconds is of a file system that keeps whole seconds, or steps of
/// two: what has that time can have come at any moment in them.
fn age_ms(t: (i64, i64)) -> i64 {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_REALTIME, &mut now) };
    let step = if t.1 == 0 { 2000 } else { 0 };
    (now.tv_sec - t.0) * 1000 + (now.tv_nsec - t.1) / 1_000_000 - step
}

/// Whether whatever changes from now on gets a later time than this one of a file. The kernel gives files the time of its last
/// tick, and `CLOCK_REALTIME_COARSE` is that clock.
pub fn tick_is_over(t: (i64, i64)) -> bool {
    // As in `age_ms`: FAT has the longest steps, of two seconds.
    let end = if t.1 == 0 { t.0 + 2 } else { t.0 };
    file_tick() > (end, t.1)
}

/// The time that a file gets which changes now.
pub fn file_tick() -> (i64, i64) {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_REALTIME_COARSE, &mut now) };
    (now.tv_sec, now.tv_nsec)
}

/// Whether a file with this time can have got it since that tick.
pub fn is_since(t: (i64, i64), tick: (i64, i64)) -> bool {
    let end = if t.1 == 0 { t.0 + 2 } else { t.0 };
    (end, t.1) >= tick
}

/// The same for what is at a path. Where the times may come from another clock, it has to be older than any tick on top of that.
pub fn tells(path: &[u8], t: (i64, i64)) -> bool {
    tick_is_over(t) && (age_ms(t) >= 50 || has_the_kernels_clock(path))
}

/// Whether the file system at this path is one that takes its times from this kernel's clock. A layered one (overlayfs) has those
/// of the file system below it, and does not say which one that is.
pub fn has_the_kernels_clock(path: &[u8]) -> bool {
    is_on_one_of(path, &[EXT4_SUPER_MAGIC, BTRFS_SUPER_MAGIC, TMPFS_MAGIC, F2FS, XFS])
}

/// Whether a file at this path gets a new time with the first change through a map that somebody makes from now on. On tmpfs a page
/// that was read through the map before can be changed without that, and of any other file system the recorder does not know it.
pub fn moves_with_a_map(path: &[u8]) -> bool {
    is_on_one_of(path, &[EXT4_SUPER_MAGIC, BTRFS_SUPER_MAGIC, F2FS, XFS])
}

// These two have no name in `libc` for every target.
const F2FS: i64 = 0xF2F5_2010;
const XFS: i64 = 0x5846_5342;

fn is_on_one_of(path: &[u8], those: &[i64]) -> bool {
    let mut of: statfs64 = unsafe { std::mem::zeroed() };
    let Ok(path) = std::ffi::CString::new(path) else { return false };
    let is_asked = unsafe { statfs64(path.as_ptr(), &mut of) } == 0;
    is_asked && those.contains(&of.f_type)
}

/// Whether the `write` that gave a file of this size this time can still go on, since a file gets its time as a write begins. One
/// call writes 2 GiB at most, and here it gets ten seconds and one more for each 4 MB of the file.
pub fn can_go_on(t: (i64, i64), size: i64) -> bool {
    age_ms(t) < 10_000 + size.min(1 << 31) / 4000
}

/// Waits until [`tick_is_over`]. That takes a tick of the clock at most, and up to two seconds where a file system keeps whole
/// seconds. A time from further ahead is that of a clock that was put back, or of another machine, and nobody waits for it.
pub fn outlast(t: (i64, i64)) {
    let step = if t.1 == 0 { 2000 } else { 0 };
    while !tick_is_over(t) && age_ms(t) > -20 - step {
        std::thread::sleep(Duration::from_micros(500));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Read;
    use std::os::unix::fs::OpenOptionsExt;
    use std::sync::atomic::{AtomicBool, AtomicI32, Ordering::SeqCst};

    thread_local! {
        /// Whether this thread reads as if the kernel refused it `process_vm_readv`.
        pub static PEEKS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    }

    /// A process with the memory that this one has now. It does nothing.
    struct Copied(i32);

    impl Copied {
        fn new() -> Self {
            match unsafe { fork() } {
                0 => loop {
                    unsafe { pause() };
                },
                pid => {
                    assert!(pid > 0);
                    Self(pid)
                }
            }
        }

        /// One that stands still, and that this thread traces.
        fn stopped() -> Self {
            let one = Self::new();
            one.trace();
            one.stop();
            one
        }

        /// The same, but it closed its memory to all others once it was traced.
        fn closed() -> Self {
            let (mut to, mut from, mut byte) = ([0; 2], [0; 2], 0_u8);
            assert_eq!(unsafe { (pipe2(to.as_mut_ptr(), O_CLOEXEC), pipe2(from.as_mut_ptr(), O_CLOEXEC)) }, (0, 0));
            let pid = unsafe { fork() };
            if pid == 0 {
                unsafe {
                    let is_traced = libc::read(to[0], (&raw mut byte).cast(), 1) == 1;
                    if is_traced && prctl(PR_SET_DUMPABLE, 0) == 0 {
                        write(from[1], (&raw const byte).cast(), 1);
                    }
                    loop {
                        pause();
                    }
                }
            }
            assert!(pid > 0);
            let one = Self(pid);
            one.trace();
            unsafe {
                assert_eq!(write(to[1], (&raw const byte).cast(), 1), 1);
                let mut answer = pollfd { fd: from[0], events: POLLIN, revents: 0 };
                assert_eq!(poll(&raw mut answer, 1, 20_000), 1, "the process did not close its memory");
                assert!([to, from].concat().into_iter().all(|end| close(end) == 0));
            }
            one.stop();
            one
        }

        fn trace(&self) {
            assert_eq!(unsafe { ptrace(PTRACE_SEIZE, self.0, 0, PTRACE_O_EXITKILL as c_ulong) }, 0);
        }

        fn stop(&self) {
            let mut status = 0;
            unsafe {
                assert_eq!(ptrace(PTRACE_INTERRUPT, self.0, 0, 0), 0);
                assert_eq!(waitpid(self.0, &raw mut status, __WALL), self.0);
            }
            assert!(WIFSTOPPED(status));
        }
    }

    impl Drop for Copied {
        fn drop(&mut self) {
            end(self.0);
        }
    }

    /// Two pages with these bytes at their end and other ones before, and nothing mapped behind them.
    struct Pages(*mut u8);

    impl Pages {
        const SIZE: usize = 2 * PAGE;

        /// No byte is zero, and some words are -1, which the C library gives for an error too.
        fn byte(at: usize) -> u8 {
            if (at / 8).is_multiple_of(5) { 0xff } else { (at * 7 % 251) as u8 + 1 }
        }

        fn new(last: &[u8]) -> Self {
            let kind = MAP_PRIVATE | MAP_ANONYMOUS;
            let at = unsafe { mmap(std::ptr::null_mut(), Self::SIZE + PAGE, PROT_READ | PROT_WRITE, kind, -1, 0) };
            assert_ne!(at, MAP_FAILED);
            let all = Self(at.cast());
            for (byte, to) in unsafe { std::slice::from_raw_parts_mut(all.0, Self::SIZE) }.iter_mut().enumerate() {
                *to = Self::byte(byte);
            }
            unsafe {
                std::ptr::copy_nonoverlapping(last.as_ptr(), all.0.add(Self::SIZE - last.len()), last.len());
                // Not given back, so that nothing else comes to lie there.
                assert_eq!(mprotect(at.byte_add(Self::SIZE), PAGE, PROT_NONE), 0);
                assert_eq!(madvise(at, Self::SIZE, MADV_DOFORK), 0);
                assert_eq!(madvise(at.byte_add(Self::SIZE), PAGE, MADV_DONTFORK), 0);
            }
            all
        }

        /// The address of the byte that lies so many before the end.
        fn before_end(&self, bytes: usize) -> u64 {
            self.0 as u64 + (Self::SIZE - bytes) as u64
        }
    }

    impl Drop for Pages {
        fn drop(&mut self) {
            assert_eq!(unsafe { munmap(self.0.cast(), Self::SIZE + PAGE) }, 0);
        }
    }

    #[test]
    fn a_peek_gives_what_one_read_gives_up_to_the_last_byte_of_the_memory() {
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let pages = Pages::new(b"");
        let one = Copied::stopped();
        let (mut whole, mut short, mut none) = (0, 0, 0);
        let places = (0..=40).chain([PAGE - 3, PAGE, PAGE + 5, Pages::SIZE - 3]);
        for before in places {
            for len in (1..=48).chain([PAGE, Pages::SIZE]) {
                let there = len.min(before);
                let must = if there == 0 { Err(EFAULT) } else { Ok(there) };
                *[&mut whole, &mut short, &mut none][if there == len { 0 } else { usize::from(there == 0) + 1 }] += 1;
                let (mut peeked, mut copied) = (vec![0; len], vec![0; len]);
                assert_eq!(peek(one.0, pages.before_end(before), &mut peeked, false), must, "{before}, {len}");
                let bytes: Vec<u8> = (Pages::SIZE - before..).take(there).map(Pages::byte).collect();
                assert!(peeked[..there] == bytes, "{before}, {len}");
                if !must_peek() {
                    assert_eq!(copy(one.0, pages.before_end(before), &mut copied), must, "{before}, {len}");
                    assert!(copied == peeked, "{before}, {len}");
                }
            }
        }
        assert!(whole > 0 && short > 0 && none > 0, "{whole}, {short}, {none}");
    }

    /// A path that lost its end would be a question about another file, and nobody would see that.
    #[test]
    fn a_text_whose_zero_is_the_last_byte_of_the_memory_is_read_whole() {
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        for peeks in [false, true] {
            PEEKS.set(peeks);
            for len in (0..=33).chain([255, 256, 257, 4094, 4095]) {
                let text: Vec<u8> = (0..len).map(|at| b"/\xff\xff\xff\xff\xff\xff\xff\xffname"[at % 13]).collect();
                let pages = Pages::new(&[&text[..], b"\0"].concat());
                let one = Copied::stopped();
                assert!(text_at(one.0, pages.before_end(len + 1)).as_ref() == Ok(&text), "{len} bytes, peeks {peeks}");
                // What stands behind the zero does not count.
                let (pages, one) = (Pages::new(&[&text[..], b"\0more"].concat()), drop(one));
                let ((), one) = (one, Copied::stopped());
                assert!(text_at(one.0, pages.before_end(len + 5)).as_ref() == Ok(&text), "{len} bytes, peeks {peeks}");
            }
            // The kernel refuses one with no zero at its end, and one that is longer than it takes.
            let (pages, long) = (Pages::new(b"/no/end"), [&[b'n'; 4096][..], b"\0"].concat());
            assert_eq!(text_at(Copied::stopped().0, pages.before_end(7)), Err(EFAULT), "peeks {peeks}");
            let pages = Pages::new(&long);
            assert_eq!(text_at(Copied::stopped().0, pages.before_end(4097)), Err(EFAULT), "peeks {peeks}");
        }
        PEEKS.set(false);
    }

    #[test]
    fn a_process_that_dies_between_two_words_gives_an_error_and_not_the_words_until_then() {
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let pages = Pages::new(b"");
        let (mut whole, mut dead) = (0, 0);
        for round in 0..150 {
            let one = Copied::stopped();
            let pid = one.0;
            let (say, said) = std::sync::mpsc::channel();
            let killer = std::thread::spawn(move || {
                said.recv().unwrap();
                let began = Instant::now();
                while began.elapsed() < Duration::from_micros(round) {}
                assert_eq!(unsafe { kill(pid, SIGKILL) }, 0);
            });
            say.send(()).unwrap();
            match peek(pid, pages.before_end(Pages::SIZE), &mut [0; Pages::SIZE], false) {
                Ok(Pages::SIZE) => whole += 1,
                Err(ESRCH) => dead += 1,
                other => panic!("{other:?} in round {round}"),
            }
            killer.join().unwrap();
        }
        assert!(dead > 0, "none died in time, {whole} were whole");
    }

    /// The kernel gives the same error for both. A dead one asks nothing more, and the other one goes on and asks.
    #[test]
    fn a_process_that_nobody_may_peek_at_is_not_taken_for_a_dead_one() {
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let pages = Pages::new(b"");
        let one = Copied::new();
        let peeks = || peek(one.0, pages.before_end(8), &mut [0; 8], false);
        assert_eq!(peeks(), Err(EPERM));
        assert_eq!(unsafe { kill(one.0, SIGKILL) }, 0);
        while !is_dead(one.0) {
            std::thread::yield_now();
        }
        assert_eq!(peeks(), Err(ESRCH));
    }

    /// A process can close its memory to all others while it is traced. A peek then gives the error of an address that is not there.
    #[test]
    fn a_closed_memory_is_not_taken_for_an_address_that_is_not_there() {
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let pages = Pages::new(b"/a/name\0");
        let one = Copied::closed();
        // Who may trace everything can read it all the same.
        let status = std::fs::read_to_string("/proc/self/status").unwrap();
        let held = status.lines().find_map(|line| line.strip_prefix("CapEff:")).unwrap();
        let may_all = u64::from_str_radix(held.trim(), 16).unwrap() >> 19 & 1 == 1;
        let there = if may_all { Ok(b"/a/name".to_vec()) } else { Err(EPERM) };
        for peeks in [false, true] {
            PEEKS.set(peeks);
            assert_eq!(text_at(one.0, pages.before_end(8)), there, "peeks {peeks}");
            assert_eq!(words::<1>(one.0, pages.before_end(8)).map(|_| ()), there.clone().map(|_| ()), "peeks {peeks}");
        }
        PEEKS.set(false);
        assert_eq!(unsafe { kill(one.0, SIGKILL) }, 0);
        while !is_dead(one.0) {
            std::thread::yield_now();
        }
        assert_eq!(peek(one.0, pages.before_end(8), &mut [0; 8], true), Err(ESRCH));
    }

    /// The fine clock says nothing of that: the one of the files was up to 20 ms behind it on a busy machine, with ticks of 1 ms.
    #[test]
    fn what_changes_once_the_time_of_a_file_tells_gets_a_later_time() {
        use std::os::unix::ffi::OsStrExt;
        for dir in [std::env::temp_dir(), "/dev/shm".into()] {
            let at = dir.join(format!("observer-tells-{}", std::process::id()));
            let path = at.as_os_str().as_bytes();
            let write = |text: &str| {
                std::fs::write(&at, text).unwrap();
                let there = crate::answer::stat(path, true).unwrap();
                (there.st_ctime, there.st_ctime_nsec)
            };
            let (mut same, mut waited, mut longest) = (0, Duration::ZERO, Duration::ZERO);
            const TIMES: u32 = 300;
            for _ in 0..TIMES {
                // How often two changes have one time where nobody waits: only there the rest shows something.
                let was = write("one");
                let first = write("two");
                same += u32::from(was == first);
                let from = Instant::now();
                while !tells(path, first) {
                    std::thread::sleep(Duration::from_micros(100));
                }
                waited += from.elapsed();
                longest = longest.max(from.elapsed());
                assert!(write("six") > first, "{}: a later change has the same time", dir.display());
            }
            std::fs::remove_file(&at).unwrap();
            let is_own = has_the_kernels_clock(dir.as_os_str().as_bytes());
            let mean = waited / TIMES;
            println!(
                "{}: the kernel's clock: {is_own}; {same} of {TIMES} changes had the time of the one before; waited {mean:?} for each, \
                 {longest:?} at most",
                dir.display()
            );
            assert!(!is_own || mean < Duration::from_millis(25), "{mean:?} for each");
        }
    }

    /// Such a time can not be given to a file on this machine, so it is made up here.
    #[test]
    fn a_time_in_whole_seconds_says_nothing_of_the_moment_in_them() {
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .expect("a clock")
            .as_secs()
            .cast_signed();
        assert!(age_ms((now - 1, 0)) < 20, "it can have changed just now");
        assert!(age_ms((now - 1, 1)) >= 20, "a file system that keeps nanoseconds says when");
        assert!(age_ms((now - 4, 0)) >= 20, "whatever came in that step is over");
        const GB: i64 = 1 << 30;
        for (age, size, is_long) in [
            (8, 0, true),
            (12, 100, false),
            (30, 100_000_000, true),
            (40, 100_000_000, false),
            (500, 2 * GB, true),
            (600, 500 * GB, false),
            (-5, 0, true),
        ] {
            assert_eq!(can_go_on((now - age, 1), size), is_long, "a write of {size} bytes that began {age} s ago");
        }
    }

    /// The thread of which the kernel says here not how long it had a processor.
    static NOT_COUNTED: AtomicI32 = AtomicI32::new(0);

    pub fn is_counted(tid: i32) -> bool {
        NOT_COUNTED.load(SeqCst) != tid
    }

    /// Somebody can ask of a call long before it goes on. Then its thread gets no processor for a while, since another one has it. Who takes
    /// the call for made looks at what was there before it.
    #[test]
    fn a_call_that_goes_on_late_is_not_through_before_its_thread_had_a_processor() {
        let pipe = std::env::temp_dir().join(format!("observer-goes-on-late-{}", std::process::id()));
        let name = std::ffi::CString::new(pipe.as_os_str().as_bytes()).unwrap();
        assert_eq!(unsafe { mkfifo(name.as_ptr(), 0o600) }, 0);
        let mut one: cpu_set_t = unsafe { std::mem::zeroed() };
        assert!(unsafe { sched_getaffinity(0, size_of_val(&one), &raw mut one) } == 0);
        let last = (0..CPU_SETSIZE as usize).rfind(|at| unsafe { CPU_ISSET(*at, &one) }).unwrap();
        let pin = || unsafe {
            let mut one: cpu_set_t = std::mem::zeroed();
            CPU_SET(last, &mut one);
            assert_eq!(sched_setaffinity(0, size_of_val(&one), &raw const one), 0);
        };
        let args = [AT_FDCWD as u64, name.as_ptr() as u64, O_WRONLY as u64, 0, 0, 0];
        let (is_over, is_made) = (AtomicBool::new(false), AtomicBool::new(false));
        let (say, said) = std::sync::mpsc::channel();
        /// Lets every thread of this test go, also where the test fails before its end. Else it would stand still for good.
        struct Ends<'a>(&'a AtomicBool, &'a std::path::Path);
        impl Drop for Ends<'_> {
            fn drop(&mut self) {
                self.0.store(true, SeqCst);
                // With this end of the pipe open no one waits in its call.
                std::mem::forget(File::options().read(true).write(true).open(self.1));
            }
        }
        let (mut met, mut wrong) = (0, 0);
        std::thread::scope(|threads| {
            let _ends = Ends(&is_over, &pipe);
            threads.spawn(|| {
                pin();
                while !is_over.load(SeqCst) {
                    std::hint::spin_loop();
                }
            });
            for _ in 0..200 {
                is_made.store(false, SeqCst);
                let late = threads.spawn(|| {
                    pin();
                    let last = sched_param { sched_priority: 0 };
                    assert_eq!(unsafe { sched_setscheduler(0, SCHED_IDLE, &raw const last) }, 0);
                    say.send(unsafe { gettid() }).unwrap();
                    let file = unsafe { syscall(SYS_openat, args[0], args[1], args[2], args[3], args[4], args[5]) };
                    is_made.store(true, SeqCst);
                    unsafe { close(file as i32) };
                });
                const SOON: Duration = Duration::from_secs(60);
                let tid = said.recv_timeout(SOON).expect("UNKNOWN: the thread of the call did not start");
                let (call, began) = (Call { tid, nr: SYS_openat as i32, arch: 0, args }, Instant::now());
                NOT_COUNTED.store(call.tid, SeqCst);
                // A process that another test starts has all that is open here until it runs its program, so the other end of the pipe from
                // the round before too. Then the call waits for nobody, and this round shows nothing.
                while is_in_call(&call) != Some(true) && !is_made.load(SeqCst) {
                    assert!(began.elapsed() < SOON, "UNKNOWN: the call was not seen in the kernel");
                    std::thread::yield_now();
                }
                if is_made.load(SeqCst) {
                    late.join().unwrap();
                    continue;
                }
                let way = Way::of(&call);
                std::thread::sleep(Duration::from_millis(5));
                let seen = Instant::now();
                wrong += usize::from(way.is_over());
                let other = File::options().read(true).custom_flags(O_NONBLOCK).open(&pipe).unwrap();
                let is_over = way.is_over();
                // Only a thread that waits for the processor all the while says something, and only right after the call was seen.
                let waits = is_in_call(&call).is_none() && !is_made.load(SeqCst);
                if waits && seen.elapsed() < Duration::from_millis(2) {
                    met += 1;
                    wrong += usize::from(is_over);
                }
                late.join().unwrap();
                drop(other);
                if met == 5 {
                    break;
                }
            }
        });
        std::fs::remove_file(pipe).unwrap();
        assert_eq!(wrong, 0, "a call counted for made that was not made yet, {met} times seen");
        assert!(met > 0, "UNKNOWN: no thread was seen while it waited for the processor");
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
    #[test]
    fn nobody_looks_for_the_processes_of_a_work_that_is_over() {
        let (stays, gone) = (Heard::default(), (i32::MAX, (7, 9)));
        for (is_over, lists) in [(false, 1), (true, 0)] {
            let mut goes = Heard::default();
            goes.hears(gone.0, gone.1);
            assert!(stays.is_anothers(gone.0, gone.1));
            if is_over {
                goes.is_over();
            }
            let before = LISTS.get();
            drop(goes);
            assert_eq!(LISTS.get() - before, lists, "is over: {is_over}");
            assert!(!stays.is_anothers(gone.0, gone.1), "nothing is kept of one that has ended");
            assert!(!Heard::all().stacks.contains_key(&gone.1.1));
        }
    }

    #[test]
    fn a_process_that_never_made_a_call_is_of_the_recorder_that_heard_its_maker() {
        use std::process::{Command, Stdio};
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        // Both sides of the pipe are the shell once more, with its memory, and they only wait.
        let start = || {
            let mut shell = Command::new("sh");
            shell.args(["-c", "echo ok; read one | read two; :"]).stdin(Stdio::piped()).stdout(Stdio::piped());
            let mut shell = shell.spawn().unwrap();
            shell.stdout.as_mut().unwrap().read_exact(&mut [0; 3]).unwrap();
            let pid = shell.id().cast_signed();
            let made = loop {
                match below(pid)[..] {
                    [one, other] => break [one, other],
                    _ => std::thread::yield_now(),
                }
            };
            (shell, pid, made)
        };
        let ((mut shell, pid, made), (mut stranger, _, strangers)) = (start(), start());
        let now = |pid: i32| program(pid).unwrap();
        let (own, other, both) = (Heard::default(), Heard::default(), Heard::default());
        other.hears(pid, now(pid));
        both.hears(-1, now(pid));
        let is = |who: &Heard, pids: [i32; 2]| pids.map(|pid| who.is_anothers(pid, now(pid)));
        assert_eq!(is(&own, made), [true; 2]);
        assert_eq!(is(&other, made), [false; 2]);
        assert_eq!(is(&both, made), [false; 2], "a program that both heard is for each its own");
        assert_eq!(is(&own, strangers), [false; 2], "nobody heard its maker");
        drop(both);
        drop(other);
        assert_eq!(is(&own, made), [true; 2], "they outlive the recorder of their work");
        assert_eq!(is(&own, strangers), [false; 2]);
        let was = (made[0], now(made[0]));
        for shell in [&mut shell, &mut stranger] {
            drop(shell.stdin.take());
            shell.wait().unwrap();
        }
        drop(Heard::default());
        assert!(!own.is_anothers(was.0, was.1), "nothing is kept of one that has ended");
    }

    #[test]
    fn the_state_of_a_thread_stands_behind_the_name_of_its_program() {
        let text = |name: &str, state: &str, flags: u64, signals: u64| {
            format!(
                "7 ({name}) {state} 1 7 7 0 -1 {flags} 0 0 0 0 0 0 0 0 20 0 1 0 99 1 1 9 1 1 1 1 1 {signals} 0 0 0\n"
            )
        };
        let end = |is_there, is_near, is_kill| End { is_there, is_near, is_kill };
        for (text, is) in [
            (text("sh", "S", 0x40_4000, 0), end(false, false, false)),
            (text("sh", "S", 0x40_4000, !0x100), end(false, false, false)),
            (text("sh", "S", 0x40_4000, 0x100), end(false, false, true)),
            (text("sh", "R", 0x40_0400, 0), end(false, false, true)),
            (text("sh", "R", 0x40_0004, 0), end(false, true, false)),
            (text("sh", "Z", 0x40_800c, 0), end(true, true, false)),
            (text("sh", "Z", 0x40_840c, 0), end(true, true, true)),
            (text("sh", "X", 0x40_800c, 0), end(true, true, false)),
            (text("a) Z 1 7 7 0 -1 4 (b", "S", 0x40_4000, 0), end(false, false, false)),
        ] {
            assert_eq!(state_in(&text), Some(is), "{text}");
        }
        assert_eq!(end_of(std::process::id().cast_signed()), End::default());
        assert_eq!(end_of(i32::MAX), end(true, true, false));
    }

    /// The kernel can refuse a look for a reason that has nothing to do with who is looked at: here the recorder has no
    /// descriptor left. Then nobody has ended, and nothing is said.
    #[test]
    fn what_the_recorder_cannot_read_is_no_answer() {
        const ALONE: &str = "OBSERVER_TEST_ALONE";
        if std::env::var_os(ALONE).is_none() {
            // The limit is of the whole process, and the other tests are in this one.
            let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
            let mut again = std::process::Command::new(std::env::current_exe().unwrap());
            again.args(["--exact", "mem::tests::what_the_recorder_cannot_read_is_no_answer"]).env(ALONE, "1");
            let done = again.output().unwrap();
            let said = String::from_utf8_lossy(&done.stdout);
            assert!(done.status.success() && said.contains("1 passed"), "{said}");
            return;
        }
        let (me, above) = (std::process::id().cast_signed(), unsafe { getppid() });
        let of = Holders { own: vec![me], around: Vec::new(), others: Vec::new() };
        let look = || (end_of(me), whose(above), crate::answer::host("identity"));
        let before = look();
        assert_eq!((before.0, before.1), (End::default(), Whose::Stranger));
        assert_ne!(before.2, crate::Got::Unknown);
        let mut limit: rlimit = unsafe { std::mem::zeroed() };
        assert_eq!(unsafe { getrlimit(RLIMIT_NOFILE, &raw mut limit) }, 0);
        let none = rlimit { rlim_cur: 0, ..limit };
        assert_eq!(unsafe { setrlimit(RLIMIT_NOFILE, &raw const none) }, 0);
        let (now, held) = (look(), held(&of));
        assert_eq!(unsafe { setrlimit(RLIMIT_NOFILE, &raw const limit) }, 0);
        assert_eq!((now, held), ((End::default(), Whose::Stranger, crate::Got::Unknown), None));
    }

    #[test]
    fn who_was_killed_is_told_from_who_ended_by_itself() {
        let until = |what: &str, is: &dyn Fn() -> bool| {
            let begin = Instant::now();
            while !is() {
                assert!(begin.elapsed() < Duration::from_secs(20), "{what}");
                std::thread::sleep(Duration::from_millis(1));
            }
        };
        let bury = |pid| assert_eq!(unsafe { waitpid(pid, std::ptr::null_mut(), 0) }, pid);
        let by_itself = forked(|| ());
        until("it ends", &|| is_dead(by_itself));
        assert!(!is_killed(by_itself));
        bury(by_itself);
        assert!(!is_killed(by_itself), "nobody can tell any more");
        let killed = forked(|| unsafe { _ = pause() });
        assert!(!is_killed(killed));
        unsafe { kill(killed, SIGKILL) };
        assert!(is_killed(killed), "from the moment of the kill");
        until("it ends", &|| is_dead(killed));
        assert!(is_killed(killed));
        bury(killed);
    }

    /// Makes a process that does this and never comes back. It has nothing open but the first three.
    fn forked(does: impl Fn()) -> i32 {
        let pid = unsafe { fork() };
        if pid == 0 {
            // SAFETY: the process has only this thread, and calls nothing that takes a lock or memory.
            unsafe { syscall(SYS_close_range, 3, u32::MAX, 0) };
            does();
            unsafe { _exit(0) };
        }
        assert!(pid > 0);
        pid
    }

    fn end(pid: i32) {
        unsafe {
            kill(pid, SIGKILL);
            waitpid(pid, std::ptr::null_mut(), __WALL);
        }
    }

    /// The kernel takes the memory of a process first, and says only later that it has ended.
    #[test]
    fn a_process_without_memory_does_nothing_any_more() {
        const LEN: usize = 128 << 20;
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let mut was_ending = 0;
        for _ in 0..50 {
            // Much memory in small pages, which takes the kernel a while.
            let pid = forked(|| unsafe {
                let at = mmap(std::ptr::null_mut(), LEN, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
                madvise(at, LEN, MADV_NOHUGEPAGE);
                (0..LEN).step_by(PAGE).for_each(|to| at.cast::<u8>().add(to).write_volatile(1));
                raise(SIGSTOP);
            });
            while unsafe { waitpid(pid, std::ptr::null_mut(), WUNTRACED) } != pid {}
            assert!(program(pid).is_some_and(|(_, stack)| stack != 0) && !is_over(pid));
            unsafe { kill(pid, SIGKILL) };
            while !is_dead(pid) {
                if program(pid).is_none_or(|(_, stack)| stack == 0) {
                    let is_dead = is_dead(pid);
                    assert!(is_over(pid), "it has no memory any more");
                    was_ending += usize::from(!is_dead);
                }
            }
            assert!(is_over(pid) && has_ended(pid));
            end(pid);
            if was_ending > 0 {
                return;
            }
        }
        panic!("no look came between the end of the memory and that of the process, so nothing is known");
    }

    /// Of a process whose first thread has ended the kernel says that it has ended, and another one is at work.
    #[test]
    fn a_process_lives_as_long_as_one_of_its_threads() {
        extern "C" fn waits(_: *mut c_void) -> c_int {
            loop {
                unsafe { pause() };
            }
        }
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let file = concat!(env!("CARGO_MANIFEST_DIR"), "/Cargo.toml");
        let (path, mut stack) = (std::ffi::CString::new(file).unwrap(), vec![0u128; 4096]);
        let top = stack.as_mut_ptr_range().end;
        let before = now();
        let pid = forked(|| unsafe {
            libc::open(path.as_ptr(), O_RDONLY);
            let shares = CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_SYSVSEM | CLONE_THREAD;
            if clone(waits, top.cast(), shares, std::ptr::null_mut()) > 0 {
                syscall(SYS_exit, 0);
            }
        });
        while !is_dead(pid) {
            std::thread::yield_now();
        }
        let is_there = (has_ended(pid), is_over(pid));
        let me = std::process::id().cast_signed();
        let orphans = Orphans { first: -1, is_adopted: &|_, _| false, is_others: &|_| false };
        let left = started_below(me, before, &orphans).unwrap();
        let open = held(&Holders { own: vec![pid], around: Vec::new(), others: Vec::new() });
        end(pid);
        assert_eq!(is_there, (false, false));
        assert!(left.iter().any(|(one, _)| *one == pid), "{left:?}");
        use std::os::unix::fs::MetadataExt;
        let of = std::fs::metadata(file).unwrap();
        assert!(open.is_some_and(|open| open.contains(&(of.dev(), of.ino()))), "what it has open");
        assert!(has_ended(pid) && is_over(pid));
    }

    /// Between two looks a process can get another parent, and then what is known of the first one says nothing of it.
    #[test]
    fn whose_an_orphan_is_nobody_says_by_a_process_that_ended_in_the_middle() {
        use std::os::unix::process::CommandExt;
        use std::process::{Command, Stdio};
        let _alone = STARTS.lock().unwrap_or_else(|held| held.into_inner());
        assert_eq!(unsafe { prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }, 0);
        // Only a process with one filter more than this program is taken for one of a work.
        let filters = || unsafe {
            let mut allow = sock_filter { code: (BPF_RET | BPF_K) as u16, jt: 0, jf: 0, k: SECCOMP_RET_ALLOW };
            let program = sock_fprog { len: 1, filter: &raw mut allow };
            match prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
                + prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, &raw const program)
            {
                0 => Ok(()),
                _ => Err(std::io::Error::last_os_error()),
            }
        };
        for is_anothers in [true, false] {
            let before = now();
            let mut shell = Command::new("sh");
            shell.args(["-c", "sleep 99 & echo $!; read stop"]).stdin(Stdio::piped()).stdout(Stdio::piped());
            let mut shell = unsafe { shell.pre_exec(filters) }.spawn().unwrap();
            let mut said = Vec::new();
            while said.last() != Some(&b'\n') {
                let mut byte = [0];
                shell.stdout.as_mut().unwrap().read_exact(&mut byte).unwrap();
                said.push(byte[0]);
            }
            let made: i32 = String::from_utf8(said).unwrap().trim().parse().unwrap();
            let (top, shell) = (shell.id().cast_signed(), std::cell::RefCell::new(Some(shell)));
            let is_others = |one: i32| {
                // This is asked more than once, and by then another process can have the number.
                if one == top
                    && let Some(mut shell) = shell.take()
                {
                    shell.kill().unwrap();
                    // A recorder that another test has in this program can bury it first, as an orphan of its own work. Then it has ended.
                    let ended = shell.wait();
                    assert!(
                        ended.as_ref().map_or_else(|error| error.raw_os_error() == Some(ECHILD), |_| true),
                        "{ended:?}"
                    );
                }
                one == made && is_anothers
            };
            let orphans = Orphans { first: -1, is_adopted: &|_, _| false, is_others: &is_others };
            let left = started_below(-1, before, &orphans).unwrap();
            let has_ended = is_dead(top);
            end(made);
            assert!(has_ended, "nobody asked for the one above it");
            assert_eq!(left.iter().any(|(one, _)| *one == made), !is_anothers, "{left:?}");
        }
    }
}
