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

use crate::filter::ARCH_X86_64;
use crate::mem::{self, Way};
use crate::name::Place;
use crate::own::below;
use crate::world::Call;
use libc::*;
use std::cell::RefCell;
use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering::*};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock};
use std::time::{Duration, Instant};

/// The last call of each thread.
#[derive(Default)]
pub struct Order {
    all: Mutex<Last>,
}

#[derive(Default)]
struct Last {
    of: HashMap<i32, Arc<Heard>>,
    /// Those that change a name and are not known to be over.
    changing: Vec<Arc<Heard>>,
}

/// A call that the recorder heard.
pub struct Heard {
    call: Call,
    /// Whether it can make something at a name, take it away or turn it.
    pub changes: bool,
    /// Whose it is, once something was asked for it.
    span: OnceLock<usize>,
    /// The places to which it comes, once it is read. The recorder looked for them then. To look now could take until this call is over,
    /// where the work itself serves the file system.
    places: OnceLock<Vec<Arc<Place>>>,
    /// Since somebody first asked whether it is over.
    way: OnceLock<Way>,
    /// Its thread has made another call since, or somebody saw that this one is over.
    is_over: AtomicBool,
}

/// The call that this thread of the recorder reads.
struct Reads {
    heard: Arc<Heard>,
    places: Vec<Arc<Place>>,
    /// The calls of other threads that came before this one and can still be on their way. If this one changes nothing, only those that
    /// do.
    earlier: Vec<Arc<Heard>>,
}

thread_local! {
    static READS: RefCell<Option<Reads>> = const { RefCell::new(None) };
}

impl Order {
    /// This thread of the recorder begins to read a call.
    pub fn comes(&self, call: &Call) {
        let changes = changes_names(call);
        let heard = Arc::new(Heard {
            call: *call,
            changes,
            span: OnceLock::new(),
            places: OnceLock::new(),
            way: OnceLock::new(),
            is_over: AtomicBool::new(false),
        });
        let mut all: MutexGuard<Last> = self.all.lock().unwrap_or_else(|held| held.into_inner());
        if all.of.len() == all.of.capacity() {
            all.of.retain(|tid, _| !mem::is_gone(*tid));
        }
        if let Some(last) = all.of.insert(call.tid, heard.clone()) {
            last.is_over.store(true, SeqCst);
        }
        all.changing.retain(|one| !one.is_over());
        let is_earlier = |one: &&Arc<Heard>| one.call.tid != call.tid && !one.is_over();
        let earlier = if changes {
            all.of.values().filter(is_earlier).cloned().collect()
        } else {
            all.changing.iter().filter(is_earlier).cloned().collect()
        };
        if changes {
            all.changing.push(heard.clone());
        }
        drop(all);
        READS.set(Some(Reads { heard, places: Vec::new(), earlier }));
    }
}

/// The call that this thread of the recorder reads is read, and goes on its way.
pub fn is_read() {
    if let Some(Reads { heard, places, .. }) = READS.take() {
        let _ = heard.places.set(places);
    }
}

/// The call that this thread of the recorder reads is of this span, if it is one of this thread of the work.
pub fn is_of(tid: i32, span: usize) {
    READS.with_borrow(|reads| {
        if let Some(reads) = reads.as_ref().filter(|reads| reads.heard.call.tid == tid) {
            let _ = reads.heard.span.set(span);
        }
    });
}

/// The call that this thread of the recorder reads comes to this place.
pub fn comes_to(place: &Arc<Place>) {
    READS.with_borrow_mut(|reads| {
        if let Some(reads) = reads
            && reads.places.last().is_none_or(|last| last != place)
        {
            reads.places.push(place.clone());
        }
    });
}

/// The calls for which the one that this thread of the recorder reads can have to wait, and whether it changes a name itself.
pub fn earlier() -> Option<(Vec<Arc<Heard>>, bool)> {
    READS.with_borrow_mut(|reads| {
        let reads = reads.as_mut()?;
        reads.earlier.retain(|one| !one.is_over());
        (!reads.earlier.is_empty()).then(|| (reads.earlier.clone(), reads.heard.changes))
    })
}

impl Heard {
    fn is_over(&self) -> bool {
        self.is_over.load(SeqCst)
    }

    /// Whose it is, or nobody's where it asked for nothing. While nobody knows that, this waits. `None` where that takes too long.
    pub fn span(&self) -> Option<Option<usize>> {
        let is_known = || self.span.get().is_some() || self.places.get().is_some();
        self.until(is_known).then(|| self.span.get().copied())
    }

    /// The places to which it comes, once it is read. `None` where that takes too long.
    pub fn places(&self) -> Option<&[Arc<Place>]> {
        self.until(|| self.places.get().is_some()).then(|| self.places.get().map_or(&[][..], |places| places))
    }

    /// Whether the kernel can still be at it.
    pub fn is_on_its_way(&self) -> bool {
        #[cfg(test)]
        if scene::is_in(self.call.tid) {
            return !self.is_over();
        }
        if !self.is_over() && self.way.get_or_init(|| Way::of(&self.call)).is_over() {
            self.is_over.store(true, SeqCst);
        }
        !self.is_over()
    }

    /// Waits until the kernel is through with it, and says whether it is.
    pub fn ends(&self) -> bool {
        self.until(|| !self.is_on_its_way())
    }

    /// Waits until something is so of it, or it is over. Says whether that came in time.
    fn until(&self, is_so: impl Fn() -> bool) -> bool {
        let began = Instant::now();
        let is_in_time = loop {
            if self.is_over() || is_so() {
                break true;
            }
            if began.elapsed() >= mem::MADE_WITHIN {
                break false;
            }
            #[cfg(test)]
            scene::waits_for(self.call.tid, Some(began));
            std::thread::sleep(Duration::from_micros(50));
        };
        #[cfg(test)]
        scene::waits_for(self.call.tid, None);
        is_in_time
    }
}

/// The name at which two calls meet, by the places to which each comes. `changes` says of the first and of the second one whether it
/// changes what is there.
pub fn meet<'a>(one: &'a [Arc<Place>], other: &'a [Arc<Place>], changes: [bool; 2]) -> Option<&'a [u8]> {
    let at = |one: &'a [Arc<Place>], other: &'a [Arc<Place>]| {
        let is_on_the_way =
            |name: &&Vec<u8>| other.iter().any(|to| std::iter::once(&to.name).chain(&to.by).any(|at| below(at, name)));
        one.iter().map(|to| &to.name).find(is_on_the_way).map(|name| &name[..])
    };
    let by_the_one = changes[0].then(|| at(one, other)).flatten();
    by_the_one.or_else(|| changes[1].then(|| at(other, one)).flatten())
}

/// Whether a call changes nothing at any path. Whatever is not known to be such a call counts as one that does.
pub fn only_asks(call: &Call) -> bool {
    let reads = |flags: u64| flags as i32 & (O_ACCMODE | O_CREAT | O_TRUNC) == O_RDONLY;
    call.arch == ARCH_X86_64
        && match call.nr.into() {
            SYS_open => reads(call.args[1]),
            SYS_openat => reads(call.args[2]),
            SYS_stat | SYS_lstat | SYS_newfstatat | SYS_statx | SYS_access | SYS_faccessat | SYS_faccessat2
            | SYS_readlink | SYS_readlinkat | SYS_getdents | SYS_getdents64 | SYS_rt_sigaction => true,
            _ => false,
        }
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

/// For the scenes, in which a thread of the work stands in the recorder's own code while its call is on its way, and not in the kernel.
#[cfg(test)]
pub mod scene {
    use super::*;
    use std::collections::HashSet;
    use std::sync::LazyLock;

    static IN: LazyLock<Mutex<HashSet<i32>>> = LazyLock::new(Mutex::default);
    /// Since when a call waits for the one of such a thread.
    static WAITS: LazyLock<Mutex<HashMap<i32, Instant>>> = LazyLock::new(Mutex::default);

    pub fn is_in_its_call(tid: i32, is_in: bool) {
        let mut all = IN.lock().unwrap();
        if is_in {
            all.insert(tid)
        } else {
            all.remove(&tid)
        };
    }

    pub fn is_in(tid: i32) -> bool {
        IN.lock().unwrap().contains(&tid)
    }

    pub fn waits_for(tid: i32, since: Option<Instant>) {
        let mut all = WAITS.lock().unwrap();
        match since {
            Some(since) => drop(all.entry(tid).or_insert(since)),
            None => drop(all.remove(&tid)),
        }
    }

    pub fn has_waited_for(tid: i32, long: Duration) -> bool {
        WAITS.lock().unwrap().get(&tid).is_some_and(|since| since.elapsed() >= long)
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
            assert!(!heard.ends(), "nobody writes into the pipe");
            assert!(began.elapsed() >= 2 * mem::MADE_WITHIN, "{:?}", began.elapsed());
            is_read();
            assert_eq!(heard.span(), Some(None), "it asked for nothing");
            to.write_all(b"x").unwrap();
            assert!(heard.ends(), "it is over");
        });
    }

    #[test]
    fn a_call_that_is_not_known_to_ask_only_counts_as_a_change() {
        let is = |nr: c_long, args| only_asks(&Call { tid: 1, nr: nr as i32, arch: ARCH_X86_64, args });
        let opens = |flags: c_int| is(SYS_openat, [0, 0, flags as u64, 0, 0, 0]);
        assert!(opens(O_RDONLY) && opens(O_RDONLY | O_CLOEXEC | O_DIRECTORY) && opens(O_PATH));
        for flags in [O_WRONLY, O_RDWR, O_RDONLY | O_CREAT, O_RDONLY | O_TRUNC, O_TMPFILE | O_RDWR] {
            assert!(!opens(flags), "{flags:o}");
        }
        assert!(is(SYS_newfstatat, [0; 6]) && is(SYS_readlink, [0; 6]) && is(SYS_access, [0; 6]));
        for nr in
            [SYS_unlink, SYS_renameat2, SYS_truncate, SYS_chmod, SYS_utimensat, SYS_setxattr, SYS_execve, SYS_mount]
        {
            assert!(!is(nr, [0; 6]), "{nr}");
        }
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
}
