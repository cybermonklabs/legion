//! Two calls of one unit that meet at one name are made in the order in which the recorder heard them.
//!
//! The recorder reads a call before the kernel makes it. Where another thread or process of the unit turns a link in between, the kernel
//! goes another way than the recorder noted, and nothing in the record names the file that was read there. The same is so for a file that
//! is made or removed there. So whoever comes later waits until the earlier call is over, if one of the two changes a name on the way of
//! the other, and only then looks. A call waits only for earlier ones, so no two of them wait for each other here.
//!
//! An earlier call can itself end only once the later one is made, as where one end of a pipe with a name is opened and waits for the other
//! one. To open such a thing waits for nobody here. Whatever else takes longer than [`mem::MADE_WITHIN`] is a gap in the record, and from
//! then on no call of that unit waits, as it will run again in any case.
//!
//! What two units do to each other is no question of the order ([`crate::races`]).

use crate::answer;
use crate::filter::ARCH_X86_64;
use crate::guard::Left;
use crate::mem::{self, Way};
use crate::name::Place;
use crate::notify;
use crate::own::{below, split};
use crate::world::Call;
use libc::*;
use std::cell::RefCell;
use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering::*};
use std::sync::mpsc::{Receiver, RecvTimeoutError};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock, PoisonError};
use std::thread::Thread;
use std::time::{Duration, Instant};

/// The last call of each thread, where it is not known to be over.
#[derive(Default)]
pub struct Order {
    all: Mutex<Last>,
}

struct Last {
    of: HashMap<i32, Arc<Heard>>,
    /// Those of them that change a name.
    changing: Vec<Arc<Heard>>,
    /// With so many of each somebody asks the kernel which are over. A thread that is gone or sleeps makes no other call that would say
    /// so, and each call has to look at all that are left.
    many: [usize; 2],
}

/// So many are looked at faster than asked for.
const FEW: usize = 64;

impl Default for Last {
    fn default() -> Self {
        Self { of: HashMap::new(), changing: Vec::new(), many: [FEW; 2] }
    }
}

impl Last {
    /// Those for which the kernel is to be asked now. Nobody else asks for them until [`Last::leaves`].
    fn asks(&mut self) -> Vec<Arc<Heard>> {
        if self.of.len() < self.many[0] && self.changing.len() < self.many[1] {
            return Vec::new();
        }
        self.many = [usize::MAX; 2];
        self.of.values().cloned().collect()
    }

    /// Only those are left that are not over. Twice as many are too many again, so a call pays for no more than two.
    fn leaves(&mut self) {
        self.of.retain(|_, one| !one.is_over());
        self.changing.retain(|one| !one.is_over());
        self.many = [self.of.len(), self.changing.len()].map(|left| FEW.max(2 * left));
    }
}

/// A call that the recorder heard.
pub struct Heard {
    call: Call,
    /// Whether it can make something at a name, take it away or turn it, as far as is known by now ([`makes_nothing`]).
    changes: AtomicBool,
    /// Whose it is, once something was asked for it.
    span: OnceLock<usize>,
    /// The path that it names, once no earlier call can turn it any more, where it goes by that one alone ([`goes_by_one_path`]).
    path: OnceLock<Vec<u8>>,
    /// The places to which it comes, once it is read. The recorder looked for them then. To look now could take until this call is over,
    /// where the work itself serves the file system.
    places: OnceLock<Places>,
    /// What there is to see once the kernel made it, where that is one thing.
    done: OnceLock<Done>,
    /// Since somebody first asked whether it is over.
    way: OnceLock<Way>,
    /// Its thread has made another call since, or somebody saw that this one is over.
    is_over: AtomicBool,
    /// The threads of the recorder that sleep until more of it is read.
    asleep: Mutex<Vec<Thread>>,
}

/// The places to which a call comes.
#[derive(Default)]
pub struct Places {
    all: Vec<Arc<Place>>,
    /// Without those of which it only asks for a right, such as the directory in which it makes a name. At these it can change something, if
    /// it changes anything.
    more: Vec<Arc<Place>>,
}

impl From<Vec<Arc<Place>>> for Places {
    fn from(all: Vec<Arc<Place>>) -> Self {
        Self { more: all.clone(), all }
    }
}

impl Places {
    fn add(&mut self, place: &Arc<Place>, is_right: bool) {
        let to = [Some(&mut self.all), (!is_right).then_some(&mut self.more)];
        for list in to.into_iter().flatten().filter(|list| list.last() != Some(place)) {
            list.push(place.clone());
        }
    }

    /// The name at which this call and a later one meet, by the places to which that one comes. `changes` says of the later and of this one
    /// whether it changes what is there. Whatever is made or taken away is also a change of its directory, for one that comes to just that.
    pub fn meets<'a>(&'a self, later: &'a [Arc<Place>], changes: [bool; 2]) -> Option<&'a [u8]> {
        let at_its_directory = |at: &&Arc<Place>| later.iter().any(|to| split(&at.name).0 == &to.name[..]);
        let in_its_directory = || self.more.iter().find(at_its_directory).map(|at| &at.name[..]);
        meet(later, &self.all, [changes[0], false])
            .or_else(|| meet(later, &self.more, [false, changes[1]]))
            .or_else(|| changes[1].then(in_its_directory).flatten())
    }
}

/// What a call does at a name.
#[derive(Clone)]
pub enum Done {
    /// Something is there, where nothing was.
    Comes(Vec<u8>),
    /// Nothing is there any more.
    Goes(Vec<u8>),
    /// What was at the first name, by its device and its number, is at the second one.
    Moves(Vec<u8>, Vec<u8>, (u64, u64)),
}

impl Done {
    /// The name changes last, after all else that the kernel does for it in the directory. A call that finds this done by somebody else
    /// changes no name any more.
    fn is_seen(&self) -> bool {
        let at = |name: &[u8]| answer::stat(name, false);
        let is_gone = |name: &[u8]| at(name).is_err_and(|error| error == ENOENT);
        match self {
            Self::Comes(name) => at(name).is_ok(),
            Self::Goes(name) => is_gone(name),
            Self::Moves(from, to, number) => {
                is_gone(from) && at(to).is_ok_and(|there| (there.st_dev, there.st_ino) == *number)
            }
        }
    }
}

/// The call that this thread of the recorder reads.
struct Reads {
    heard: Arc<Heard>,
    places: Places,
    /// The calls of other threads that came before this one and can still be on their way. If this one changes nothing, only those that
    /// do.
    earlier: Vec<Arc<Heard>>,
}

thread_local! {
    static READS: RefCell<Option<Reads>> = const { RefCell::new(None) };
}

impl Order {
    fn all(&self) -> MutexGuard<'_, Last> {
        self.all.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// Whether the call of some thread that has one of these numbers and names this path first is read, where there is one.
    #[cfg(test)]
    pub fn reads_one(&self, numbers: &[c_long], path: &str) -> Option<bool> {
        let is_it = |one: &&Arc<Heard>| {
            let [first, second, ..] = one.call.args;
            let (dir, at) = match one.call.nr.into() {
                SYS_open | SYS_stat | SYS_unlink | SYS_rename | SYS_mkdir => (AT_FDCWD, first),
                _ => (first as i32, second),
            };
            numbers.contains(&one.call.nr.into())
                && mem::path(one.call.tid, dir, at)
                    .is_ok_and(|(named, ..)| named.ends_with(format!("/{path}").as_bytes()))
        };
        self.all().of.values().find(is_it).map(|one| one.places.get().is_some())
    }

    /// This thread of the recorder begins to read a call.
    pub fn comes(&self, call: &Call) {
        let changes = changes_names(call);
        let heard = Arc::new(Heard {
            call: *call,
            changes: AtomicBool::new(changes),
            span: OnceLock::new(),
            path: OnceLock::new(),
            places: OnceLock::new(),
            done: OnceLock::new(),
            way: OnceLock::new(),
            is_over: AtomicBool::new(false),
            asleep: Mutex::default(),
        });
        let mut all = self.all();
        if let Some(last) = all.of.insert(call.tid, heard.clone()) {
            last.is_over.store(true, SeqCst);
            last.wakes();
        }
        all.changing.retain(|one| !one.is_over() && one.changes());
        let is_earlier = |one: &&Arc<Heard>| one.call.tid != call.tid && !one.is_over();
        let earlier = if changes {
            all.of.values().filter(is_earlier).cloned().collect()
        } else {
            all.changing.iter().filter(is_earlier).cloned().collect()
        };
        if changes {
            all.changing.push(heard.clone());
        }
        let due = all.asks();
        drop(all);
        if !due.is_empty() {
            // One that is not read yet has not been let go.
            due.iter().filter(|one| one.places.get().is_some()).for_each(|one| {
                one.is_on_its_way();
            });
            self.all().leaves();
        }
        READS.set(Some(Reads { heard, places: Places::default(), earlier }));
    }
}

/// The call that this thread of the recorder reads is read, and goes on its way.
pub fn is_read() {
    if let Some(Reads { heard, places, .. }) = READS.take() {
        let _ = heard.places.set(places);
        heard.wakes();
    }
}

/// The call that this thread of the recorder reads is of this span, if it is one of this thread of the work.
pub fn is_of(tid: i32, span: usize) {
    READS.with_borrow(|reads| {
        if let Some(reads) = reads.as_ref().filter(|reads| reads.heard.call.tid == tid) {
            let _ = reads.heard.span.set(span);
            reads.heard.wakes();
        }
    });
}

/// The call that this thread of the recorder reads goes by this path. To read it to the end can take until the clock goes on, or until
/// others gave back the recorder's lock, and a later call can hear from this at once that the two do not meet.
pub fn goes_by(path: &[u8]) {
    READS.with_borrow(|reads| {
        if let Some(reads) = reads.as_ref().filter(|reads| goes_by_one_path(&reads.heard.call)) {
            let _ = reads.heard.path.set(path.to_vec());
            reads.heard.wakes();
        }
    });
}

/// The call that this thread of the recorder reads comes to this place, or only asks whether it has a right there.
pub fn comes_to(place: &Arc<Place>, is_right: bool) {
    READS.with_borrow_mut(|reads| {
        if let Some(reads) = reads {
            reads.places.add(place, is_right);
        }
    });
}

/// The call that this thread of the recorder reads does this, and nothing else to a name. Where that is so already, as at a link to nowhere
/// through which a file is made, it says nothing about the call.
pub fn does(done: Done) {
    if done.is_seen() {
        return;
    }
    READS.with_borrow(|reads| {
        if let Some(reads) = reads {
            let _ = reads.heard.done.set(done);
        }
    });
}

/// The call that this thread of the recorder reads would make something, and that is there already: `open` with `O_CREAT` asks so for each
/// database and each file to lock. It changes no name then, so a later call that only looks has no need to wait for it. One that takes the
/// thing away waits as before.
pub fn makes_nothing() {
    READS.with_borrow(|reads| {
        if let Some(reads) = reads {
            reads.heard.changes.store(false, SeqCst);
        }
    });
}

/// The call that this thread of the recorder reads is about to say where a path of it begins. What is over by now has done all that it does
/// to that. One that ends only after this can have moved the very directory, so it stays among the [`earlier`] ones.
pub fn begins() {
    READS.with_borrow_mut(|reads| {
        if let Some(reads) = reads {
            reads.earlier.retain(|one| !one.is_over());
        }
    });
}

/// The calls for which the one that this thread of the recorder reads can have to wait, and whether it changes a name itself.
pub fn earlier() -> Option<(Vec<Arc<Heard>>, bool)> {
    READS.with_borrow(|reads| {
        let reads = reads.as_ref()?;
        (!reads.earlier.is_empty()).then(|| (reads.earlier.clone(), reads.heard.changes()))
    })
}

impl Heard {
    fn is_over(&self) -> bool {
        self.is_over.load(SeqCst)
    }

    /// This is certain once its places are known ([`Heard::places`]).
    pub fn changes(&self) -> bool {
        self.changes.load(SeqCst)
    }

    /// Whether somebody knows whose it is, or that it is nobody's.
    pub fn is_told(&self) -> bool {
        self.span.get().is_some() || self.places.get().is_some()
    }

    /// Whether it can be of one of these, as far as somebody knows whose it is.
    pub fn can_be_of(&self, is_one: impl Fn(usize) -> bool) -> bool {
        self.span.get().map_or_else(|| self.places.get().is_none(), |span| is_one(*span))
    }

    /// Whose it is, or nobody's where it asked for nothing. While nobody knows that, this waits. `None` where that takes too long.
    pub fn span(&self) -> Option<Option<usize>> {
        self.until(|| self.is_told()).then(|| self.span.get().copied())
    }

    /// The one path that it goes by, where it is not read yet. Nothing in it where it is read, so that its places say more. `None` where that
    /// takes too long.
    pub fn path(&self) -> Option<Option<&[u8]>> {
        let is_read = || self.places.get().is_some();
        self.until(|| is_read() || self.path.get().is_some())
            .then(|| self.path.get().filter(|_| !is_read()).map(|path| &path[..]))
    }

    /// The places to which it comes, once it is read. `None` where that takes too long.
    pub fn places(&self) -> Option<&Places> {
        const NONE: &Places = &Places { all: Vec::new(), more: Vec::new() };
        self.until(|| self.places.get().is_some()).then(|| self.places.get().unwrap_or(NONE))
    }

    /// Whether the kernel can still be at it. Where it says no, this is certain: the time that the thread ran since says nothing about it.
    pub fn is_on_its_way(&self) -> bool {
        let is_seen = || self.done.get().is_some_and(Done::is_seen);
        if !self.is_over() && (is_seen() || self.way().is_over() == Some(true)) {
            self.is_over.store(true, SeqCst);
        }
        !self.is_over()
    }

    fn way(&self) -> &Way {
        self.way.get_or_init(|| Way::of(&self.call))
    }

    /// Waits until the kernel is through with it, and says whether it is. Nobody says when that is, so it asks again and again. Where that
    /// takes longer, another thread serves meanwhile. About a thread that goes on without a wait the kernel says nothing, so `leaves` stops
    /// it behind its call, where it can. `is_cut_short` hears where that stop can have changed a later call.
    pub fn ends(&self, leaves: impl Fn(&Call) -> Option<Receiver<Left>>, is_cut_short: impl Fn(&Call)) -> bool {
        const SOON: Duration = Duration::from_micros(200);
        let (began, mut aside, mut left) = (Instant::now(), None, None);
        // Once it has asked for a stop it waits for that too, though the thread makes its next call by then.
        while self.is_on_its_way() || left.is_some() {
            let waited = began.elapsed();
            if waited >= mem::MADE_WITHIN {
                return false;
            }
            if waited < SOON {
                std::thread::yield_now();
                continue;
            }
            aside.get_or_insert_with(notify::stands_aside);
            if left.is_none() && self.way().has_run_on() {
                left = leaves(&self.call);
            }
            let pause = (waited / 8).min(Duration::from_millis(1));
            match left.as_ref().map(|left| left.recv_timeout(pause)) {
                Some(Ok(at_a_later_one)) => {
                    if at_a_later_one.is_some() {
                        is_cut_short(&self.call);
                    }
                    self.is_over.store(true, SeqCst);
                    left = None;
                }
                Some(Err(RecvTimeoutError::Timeout)) => {}
                Some(Err(RecvTimeoutError::Disconnected)) => left = None,
                None => std::thread::sleep(pause),
            }
        }
        true
    }

    /// More of it is known, or it is over.
    fn wakes(&self) {
        let asleep = std::mem::take(&mut *self.asleep.lock().unwrap_or_else(PoisonError::into_inner));
        asleep.iter().for_each(Thread::unpark);
    }

    /// Waits until the recorder has read so much of it, or it is over. Says whether that came in time. It needs no other thread to serve
    /// meanwhile, unless the one that reads it waits too. To wake one for each such wait would spread the work over ever more threads.
    fn until(&self, is_so: impl Fn() -> bool) -> bool {
        const ALONE: Duration = Duration::from_millis(5);
        let (began, mut aside) = (Instant::now(), None);
        loop {
            {
                // Under this lock, so that whoever says more of it afterwards finds this thread here.
                let mut asleep = self.asleep.lock().unwrap_or_else(PoisonError::into_inner);
                if self.is_over() || is_so() {
                    return true;
                }
                asleep.push(std::thread::current());
            }
            let waited = began.elapsed();
            if waited >= mem::MADE_WITHIN {
                return false;
            }
            if waited < ALONE {
                std::thread::park_timeout(ALONE - waited);
            } else {
                aside.get_or_insert_with(notify::stands_aside);
                std::thread::park_timeout(mem::MADE_WITHIN - waited);
            }
        }
    }
}

/// Whether two names in one directory can be the same one. Some file systems fold case, some do so beyond ASCII too, and some give a file a
/// short name or leave out a dot or a space at the end. Where this can not tell, they can be.
fn can_be_one(one: &[u8], other: &[u8]) -> bool {
    let is_plain =
        |name: &[u8]| name.is_ascii() && !name.contains(&b'~') && !name.ends_with(b".") && !name.ends_with(b" ");
    one == other || !(is_plain(one) && is_plain(other)) || one.eq_ignore_ascii_case(other)
}

/// Whether a path can be what is at this name, or something below it.
fn can_be_at(path: &[u8], name: &[u8]) -> bool {
    let (dir, last) = split(name);
    let rest = if dir == b"/" {
        path.strip_prefix(b"/")
    } else {
        path.strip_prefix(dir).and_then(|rest| rest.strip_prefix(b"/"))
    };
    below(path, name)
        || rest
            .and_then(|rest| rest.split(|byte| *byte == b'/').next())
            .is_some_and(|first| !first.is_empty() && can_be_one(first, last))
}

/// The name at which two calls meet, by the places to which each comes. `changes` says of the first and of the second one whether it
/// changes what is there.
fn meet<'a>(one: &'a [Arc<Place>], other: &'a [Arc<Place>], changes: [bool; 2]) -> Option<&'a [u8]> {
    let at = |one: &'a [Arc<Place>], other: &'a [Arc<Place>]| {
        let is_on_the_way = |name: &&Vec<u8>| {
            other.iter().any(|to| std::iter::once(&to.name).chain(&to.by).any(|at| can_be_at(at, name)))
        };
        one.iter().map(|to| &to.name).find(is_on_the_way).map(|name| &name[..])
    };
    let by_the_one = changes[0].then(|| at(one, other)).flatten();
    by_the_one.or_else(|| changes[1].then(|| at(other, one)).flatten())
}

/// Whether a call names one path, and comes nowhere but to what is there, to what a link there leads to and to the directory of each. One
/// that starts a program comes to more, and so does one with two paths.
fn goes_by_one_path(call: &Call) -> bool {
    call.arch == ARCH_X86_64
        && matches!(
            call.nr.into(),
            SYS_open
                | SYS_openat
                | SYS_creat
                | SYS_stat
                | SYS_lstat
                | SYS_newfstatat
                | SYS_statx
                | SYS_access
                | SYS_faccessat
                | SYS_faccessat2
                | SYS_readlink
                | SYS_readlinkat
                | SYS_mkdir
                | SYS_mkdirat
                | SYS_unlink
                | SYS_unlinkat
                | SYS_rmdir
        )
}

/// Whether a call can make something at a name, take it away, turn it, or give what is there other rights.
fn changes_names(call: &Call) -> bool {
    let makes = |flags: u64| flags as i32 & O_CREAT != 0;
    match call.nr.into() {
        SYS_open => makes(call.args[1]),
        SYS_openat => makes(call.args[2]),
        SYS_openat2 | SYS_creat | SYS_rename | SYS_renameat | SYS_renameat2 | SYS_link | SYS_linkat | SYS_symlink
        | SYS_symlinkat | SYS_mkdir | SYS_mkdirat | SYS_mknod | SYS_mknodat | SYS_unlink | SYS_unlinkat | SYS_rmdir
        | SYS_chmod | SYS_fchmodat | SYS_fchmodat2 | SYS_chown | SYS_lchown | SYS_fchownat => true,
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;
    use std::os::fd::AsRawFd;

    fn place(name: &str, by: &[&str]) -> Vec<Arc<Place>> {
        let bytes = |name: &str| name.as_bytes().to_vec();
        vec![Arc::new(Place { name: bytes(name), by: by.iter().map(|name| bytes(name)).collect() })]
    }

    /// Every call looks at all that are not known to be over. A thread that is gone says of none that it is.
    #[test]
    fn calls_of_threads_that_are_gone_do_not_add_up() {
        let pipe = std::env::temp_dir().join(format!("observer-order-{}", std::process::id()));
        let name = std::ffi::CString::new(pipe.as_os_str().as_encoded_bytes()).unwrap();
        assert_eq!(unsafe { mkfifo(name.as_ptr(), 0o600) }, 0);
        let (say, said) = std::sync::mpsc::channel();
        let args = [AT_FDCWD as u64, name.as_ptr() as u64, (O_WRONLY | O_CREAT) as u64, 0o600, 0, 0];
        // What fails before the pipe is open would leave the thread there for good.
        let (mut many, mut is_left) = ([0; 2], false);
        std::thread::scope(|threads| {
            threads.spawn(|| {
                say.send(unsafe { gettid() }).unwrap();
                unsafe { syscall(SYS_openat, args[0], args[1], args[2], args[3], args[4], args[5]) };
            });
            let waits = Call { tid: said.recv().unwrap(), nr: SYS_openat as i32, arch: 0, args };
            while !std::fs::read_to_string(format!("/proc/{}/syscall", waits.tid)).unwrap().starts_with("257 ") {
                std::thread::yield_now();
            }
            let order = Order::default();
            order.comes(&waits);
            is_read();
            // The kernel gives no thread such a number.
            for (tid, nr) in (5_000_000..).zip([SYS_mkdir, SYS_stat].repeat(1000)) {
                order.comes(&Call { tid, nr: nr as i32, arch: 0, args: [0; 6] });
                is_read();
            }
            let left = order.all();
            many = [left.of.len(), left.changing.len()];
            is_left = left.of.contains_key(&waits.tid) && left.changing.iter().any(|one| one.call.tid == waits.tid);
            drop(left);
            std::fs::File::open(&pipe).unwrap();
        });
        std::fs::remove_file(pipe).unwrap();
        assert!(many.iter().all(|many| *many <= 2 * FEW), "{many:?}");
        assert!(is_left, "the kernel is still at this one");
    }

    /// The thread works on for long and makes no other call that would say so.
    #[test]
    fn a_call_is_over_once_what_it_does_is_there() {
        let dir = std::env::temp_dir().join(format!("observer-done-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let at = |name: &str| dir.join(name).into_os_string().into_encoded_bytes();
        let number = || answer::stat(&at("one"), false).map(|there| (there.st_dev, there.st_ino)).unwrap();
        let makes = |name: &str| std::fs::create_dir(dir.join(name)).unwrap();
        type Does<'a> = (c_long, &'a (dyn Fn() + Sync), &'a dyn Fn() -> Done);
        let all: [Does; 3] = [
            (SYS_mkdir, &|| makes("one"), &|| Done::Comes(at("one"))),
            (SYS_rename, &|| std::fs::rename(dir.join("one"), dir.join("two")).unwrap(), &|| {
                Done::Moves(at("one"), at("two"), number())
            }),
            (SYS_rmdir, &|| std::fs::remove_dir(dir.join("two")).unwrap(), &|| Done::Goes(at("two"))),
        ];
        for (nr, does_it, done) in all {
            let (goes_on, is_made, is_over) = (AtomicBool::new(false), AtomicBool::new(false), AtomicBool::new(false));
            let waits_for = |is_so: &AtomicBool| {
                while !is_so.load(SeqCst) {
                    std::hint::spin_loop();
                }
            };
            let (say, said) = std::sync::mpsc::channel();
            let is_on_its_way = std::thread::scope(|threads| {
                threads.spawn(|| {
                    say.send(unsafe { gettid() }).unwrap();
                    waits_for(&goes_on);
                    does_it();
                    is_made.store(true, SeqCst);
                    waits_for(&is_over);
                });
                let order = Order::default();
                order.comes(&Call { tid: said.recv().unwrap(), nr: nr as i32, arch: 0, args: [0; 6] });
                does(done());
                is_read();
                goes_on.store(true, SeqCst);
                waits_for(&is_made);
                let is_on_its_way = order.all().changing[0].is_on_its_way();
                is_over.store(true, SeqCst);
                is_on_its_way
            });
            assert!(!is_on_its_way, "{nr}: what it does is there");
        }
        for done in [Done::Comes(at("")), Done::Goes(at("none"))] {
            let order = Order::default();
            order.comes(&Call { tid: 5_000_000, nr: SYS_mkdir as i32, arch: 0, args: [0; 6] });
            does(done);
            is_read();
            assert!(order.all().changing[0].done.get().is_none(), "that was so before the call");
        }
        std::fs::remove_dir(dir).unwrap();
    }

    /// Two calls meet where one changes a name at which the other is, or through which it goes.
    #[test]
    fn calls_meet_at_a_name_that_one_of_them_changes() {
        let (through, link) = (place("/one/f", &["/l"]), place("/l", &[]));
        assert_eq!(meet(&through, &link, [false, true]), Some(&b"/l"[..]));
        assert_eq!(meet(&link, &through, [true, false]), Some(&b"/l"[..]));
        assert_eq!(meet(&through, &link, [false, false]), None, "nothing changes");
        let above = place("/one", &[]);
        assert_eq!(meet(&through, &above, [false, true]), Some(&b"/one"[..]), "the directory goes");
        assert_eq!(meet(&through, &above, [true, false]), None, "a new name in a directory changes no way through it");
        assert_eq!(meet(&through, &place("/one/g", &[]), [true, true]), None);
        assert_eq!(meet(&place("/one/f", &[]), &through, [true, false]), Some(&b"/one/f"[..]));
        let both = [place("/x", &[]), link.clone()].concat();
        assert_eq!(meet(&through, &both, [false, true]), Some(&b"/l"[..]), "the second name of a call counts too");
    }

    /// A call that makes a name asks for a right at the directory, and that changes nothing there. So another one that makes a name beside it
    /// does not wait. One that comes to the directory itself does, and so does one that takes it away.
    #[test]
    fn calls_that_make_names_in_one_directory_do_not_meet() {
        let mut makes = Places::default();
        makes.add(&place("/d/one", &[])[0], false);
        makes.add(&place("/d", &[])[0], true);
        assert_eq!(makes.meets(&place("/d/other", &[]), [true, true]), None, "each makes a name of its own");
        assert_eq!(makes.meets(&place("/d/one", &[]), [false, true]), Some(&b"/d/one"[..]), "that one looks for it");
        assert_eq!(makes.meets(&place("/d", &[]), [false, true]), Some(&b"/d/one"[..]), "that one lists the directory");
        assert_eq!(makes.meets(&place("/d", &[]), [true, true]), Some(&b"/d"[..]), "that one takes the directory away");
        for (name, is_one) in [
            ("/d/ONE", true),
            ("/d/\u{f6}ne", true),
            ("/d/on~1", true),
            ("/d/one.", true),
            ("/d/ONE/x", true),
            ("/e/ONE", false),
        ] {
            let is_met = makes.meets(&place(name, &[]), [false, true]).is_some();
            assert_eq!(is_met, is_one, "{name} where a file system can take two names for one");
        }
        let mut lists = Places::default();
        lists.add(&place("/d", &[])[0], false);
        assert_eq!(lists.meets(&place("/d/one", &[]), [true, false]), None, "what the list lacks is the unit's own");
    }

    /// A call that does not end is waited for so long and no longer, and it is said.
    #[test]
    fn a_wait_has_an_end() {
        let (from, to) = std::io::pipe().unwrap();
        let (say, said) = std::sync::mpsc::channel();
        let mut byte = 0u8;
        let args = [from.as_raw_fd() as u64, &raw mut byte as u64, 1, 0, 0, 0];
        std::thread::scope(|threads| {
            let mut to = to; // is gone where this fails, so that the other thread ends
            threads.spawn(|| {
                say.send(unsafe { gettid() }).unwrap();
                unsafe { syscall(SYS_read, args[0], args[1], args[2], args[3], args[4], args[5]) };
            });
            let call = Call { tid: said.recv().unwrap(), nr: SYS_read as i32, arch: 0, args };
            while !std::fs::read_to_string(format!("/proc/{}/syscall", call.tid)).unwrap().starts_with("0 ") {
                std::thread::yield_now();
            }
            let order = Order::default();
            order.comes(&call);
            let heard = READS.with_borrow(|reads| reads.as_ref().map(|reads| reads.heard.clone())).unwrap();
            let began = Instant::now();
            assert_eq!(heard.span(), None, "nobody says whose it is");
            assert!(!heard.ends(|_| None, |_| ()), "nobody writes into the pipe");
            assert!(began.elapsed() >= 2 * mem::MADE_WITHIN, "{:?}", began.elapsed());
            is_read();
            assert_eq!(heard.span(), Some(None), "it asked for nothing");
            to.write_all(b"x").unwrap();
            assert!(heard.ends(|_| None, |_| ()), "it is over");
        });
    }

    /// Only earlier calls of other threads count, and for one that changes nothing only those that change something.
    #[test]
    fn a_call_waits_for_earlier_ones_alone() {
        let order = Order::default();
        let call = |tid, nr: c_long, args| Call { tid, nr: nr as i32, arch: 0, args };
        let reads = |call: Call| {
            order.comes(&call);
            let earlier =
                super::earlier().map_or(Vec::new(), |(earlier, _)| earlier.iter().map(|one| one.call.tid).collect());
            is_read();
            earlier
        };
        let (look, make) = ([0; 6], [0, 0, O_CREAT as u64, 0, 0, 0]);
        // Of threads that are there. Nobody asks here whether they are in these calls.
        let (one, two) = (std::process::id() as i32, 1);
        assert_eq!(reads(call(one, SYS_openat, look)), []);
        assert_eq!(reads(call(two, SYS_openat, look)), [], "neither changes anything");
        assert_eq!(reads(call(two, SYS_openat, make)), [one]);
        assert_eq!(reads(call(one, SYS_openat, look)), [two]);
        assert_eq!(reads(call(two, SYS_stat, look)), [], "that one looks");
        assert_eq!(reads(call(one, SYS_stat, look)), [], "its thread has made another call since");
    }

    /// A thread that runs says nothing of where it is, and it can be in its call for any time. Only who sees it behind the call ends the wait.
    #[test]
    fn the_time_for_which_a_thread_runs_says_nothing_about_its_call() {
        let (say, said) = std::sync::mpsc::channel();
        let is_over = AtomicBool::new(false);
        let (mut without, mut with) = ((true, Duration::ZERO), false);
        std::thread::scope(|threads| {
            threads.spawn(|| {
                say.send(unsafe { gettid() }).unwrap();
                while !is_over.load(SeqCst) {
                    std::hint::spin_loop();
                }
            });
            let order = Order::default();
            order.comes(&Call { tid: said.recv().unwrap(), nr: SYS_openat as i32, arch: 0, args: [0; 6] });
            let heard = READS.with_borrow(|reads| reads.as_ref().map(|reads| reads.heard.clone())).unwrap();
            is_read();
            let (stops, began) = (std::cell::RefCell::new(Vec::new()), Instant::now());
            without = (
                heard.ends(
                    |_| {
                        let (stop, left) = std::sync::mpsc::channel();
                        stops.borrow_mut().push(stop);
                        Some(left)
                    },
                    |_| (),
                ),
                began.elapsed(),
            );
            with = heard.ends(
                |_| {
                    let (stop, left) = std::sync::mpsc::channel();
                    stop.send(None).unwrap();
                    Some(left)
                },
                |_| (),
            );
            is_over.store(true, SeqCst);
        });
        assert!(!without.0, "after {:?} it counts as over, and nobody saw that", without.1);
        assert!(with, "somebody saw that it is over");
    }
}
