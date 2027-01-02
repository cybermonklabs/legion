//! What the kernel refuses is no doing of the unit, and what it opens of somebody else's is not the unit's own, in whatever order the
//! recorder hears of it.
//!
//! The recorder notes what a call changes before the kernel makes it. Of a call that can be refused it hears afterwards what became of it,
//! and another thread of the unit can have made its own call at that name by then. A later call at a name waits until the kernel is through
//! with the earlier one ([`crate::order`]), so only that word can be late.
//!
//! This goes through each order of such calls for one name, with each answer of the kernel and with somebody else who puts something there
//! at each moment. The recorder's own functions take the calls, as at a stop, and the files are real. What a unit got is right where the
//! same calls give the same at each start at which all questions of the record have their answers. So the truth is asked of the kernel, and
//! nothing here says how the recorder should come to its answer.

use crate::filter::ARCH_X86_64;
use crate::world::{Asks, Call, World};
use crate::{Ask, Fact, Settings, answer};
use libc::*;
use std::collections::{BTreeMap, BTreeSet};
use std::ffi::CString;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering::Relaxed};
use std::sync::mpsc::{Sender, channel};

/// A call of the unit. All but the reads can change what is at the name `n`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Kind {
    /// Opens `n` and makes it where nothing is there.
    Open,
    /// The same, and it fails where something is there.
    New,
    /// The same, and it takes away all that is in it.
    Empty,
    Mkdir,
    /// Moves a file of the unit's own there.
    MoveFile,
    /// Moves a directory of the unit's own there, with a file `f` in it.
    MoveDir,
    Unlink,
    Rmdir,
    Read,
    /// Reads `n/f`.
    ReadBelow,
    /// Opens `n/f` and makes it where nothing is there.
    OpenBelow,
    /// Gives `n` other rights.
    Mode,
    /// Reads once more by the descriptor of the read before it. The recorder hears of no such call.
    Again,
}

use Kind::*;

/// The calls that are tried where nothing is at `n` before the unit.
const ALL: [Kind; 11] = [Open, New, Empty, Mkdir, MoveFile, MoveDir, Unlink, Rmdir, Read, ReadBelow, OpenBelow];

/// What somebody else puts at `n`, or writes to what is there.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Stranger {
    Nobody,
    File(&'static str),
    /// A directory with a file `f` that says this.
    Dir(&'static str),
}

impl Stranger {
    /// Makes ready what he puts there. What he only made when he comes could have the number and all times of what the unit took away just then.
    fn makes(self, root: &Path) {
        let new = root.with_extension("new");
        let _ = fs::remove_dir_all(&new).or_else(|_| fs::remove_file(&new));
        match self {
            Self::Nobody => {}
            Self::File(says) => fs::write(&new, says).unwrap(),
            Self::Dir(says) => {
                fs::create_dir(&new).unwrap();
                fs::write(new.join("f"), says).unwrap();
            }
        }
    }

    /// Writes to the file that is there, or puts there what he has, whole at once.
    fn comes(self, root: &Path) {
        let n = root.join("n");
        let in_it = if n.is_dir() { n.join("f") } else { n.clone() };
        match self {
            Self::Nobody => {}
            Self::File(says) | Self::Dir(says) if in_it.exists() => fs::write(in_it, says).unwrap(),
            _ => fs::rename(root.with_extension("new"), n).unwrap(),
        }
    }
}

/// One call of a program, with whether the kernel refuses it for a reason that has nothing to do with the names.
type Does = (Kind, bool);

/// The places of one run, all below one directory.
struct Names {
    root: PathBuf,
}

fn text(path: &Path) -> CString {
    CString::new(path.as_os_str().as_encoded_bytes()).unwrap()
}

/// What the kernel gives for a call of this thread.
fn gave(result: i64) -> i64 {
    if result < 0 { -i64::from(std::io::Error::last_os_error().raw_os_error().unwrap()) } else { result }
}

/// What a file holds that is open here.
fn text_of(fd: i64) -> String {
    let mut bytes = [0_u8; 16];
    let got = unsafe { pread64(fd as i32, bytes.as_mut_ptr().cast(), bytes.len(), 0) };
    usize::try_from(got).map_or("a directory".to_owned(), |n| format!("{:?}", String::from_utf8_lossy(&bytes[..n])))
}

fn is_read(kind: Kind) -> bool {
    matches!(kind, Read | ReadBelow | Again)
}

impl Names {
    /// Makes the root empty, with what the unit makes before its first call at `n`, and with what was there before the unit.
    fn start(&self, calls: &[Does], was: Stranger) {
        let _ = fs::remove_dir_all(&self.root);
        fs::create_dir(&self.root).unwrap();
        was.makes(&self.root);
        was.comes(&self.root);
        for (at, (kind, _)) in calls.iter().enumerate() {
            match kind {
                MoveFile => fs::write(self.own(at), "own").unwrap(),
                MoveDir => {
                    fs::create_dir(self.own(at)).unwrap();
                    fs::write(self.own(at).join("f"), "own").unwrap();
                }
                _ => {}
            }
        }
    }

    /// What this call moves.
    fn own(&self, at: usize) -> PathBuf {
        self.root.join(format!("own{at}"))
    }

    fn n(&self) -> PathBuf {
        self.root.join("n")
    }

    /// The number of this call, the paths in it, and its flags.
    fn call(&self, at: usize, kind: Kind) -> (c_long, Vec<CString>, u64) {
        let (n, below) = (text(&self.n()), text(&self.n().join("f")));
        let opens = |flags: i32| u64::from(flags.cast_unsigned());
        match kind {
            Open => (SYS_open, vec![n], opens(O_RDWR | O_CREAT)),
            New => (SYS_open, vec![n], opens(O_RDWR | O_CREAT | O_EXCL)),
            Empty => (SYS_open, vec![n], opens(O_RDWR | O_CREAT | O_TRUNC)),
            Mkdir => (SYS_mkdir, vec![n], 0o755),
            MoveFile | MoveDir => (SYS_rename, vec![text(&self.own(at)), n], 0),
            Unlink => (SYS_unlink, vec![n], 0),
            Rmdir => (SYS_rmdir, vec![n], 0),
            Read => (SYS_open, vec![n], opens(O_RDONLY)),
            ReadBelow => (SYS_open, vec![below], opens(O_RDONLY)),
            OpenBelow => (SYS_open, vec![below], opens(O_RDWR | O_CREAT)),
            Mode => (SYS_chmod, vec![n], 0o755),
            Again => (SYS_pread64, vec![], 0),
        }
    }

    /// The kernel makes this call, or refuses it. Gives its answer and what the program learns by that. `held` is what the last read opened.
    fn makes(&self, at: usize, (kind, is_refused): Does, held: Option<i64>) -> (i64, String) {
        if is_refused {
            return (-i64::from(EMFILE), "refused".to_owned());
        }
        if kind == Again {
            return (0, held.map_or("nothing".to_owned(), text_of));
        }
        let (nr, paths, flags) = self.call(at, kind);
        let result = match &paths[..] {
            [from, to] => unsafe { syscall(nr, from.as_ptr(), to.as_ptr()) },
            [path, ..] => unsafe { syscall(nr, path.as_ptr(), flags, 0o644) },
            [] => unreachable!(),
        };
        let gave = gave(result);
        if nr != SYS_open || gave < 0 {
            return (gave, gave.to_string());
        }
        (gave, text_of(gave))
    }

    /// What the program learns where this is there before its start, and nobody comes.
    fn learns(&self, calls: &[Does], was: Stranger) -> Vec<String> {
        self.start(calls, was);
        let (mut open, mut held, mut learned) = (Vec::new(), None, Vec::new());
        for (at, call) in calls.iter().enumerate() {
            let (gave, says) = self.makes(at, *call, held);
            if gave >= 3 {
                open.push(gave);
                held = if is_read(call.0) { Some(gave) } else { held };
            }
            learned.push(says);
        }
        open.into_iter().for_each(|fd| _ = unsafe { close(fd as i32) });
        learned
    }

    /// Whether each question has this answer, where this is at `n` and the unit has not begun.
    fn hold(&self, facts: &[Fact], is: Stranger) -> bool {
        self.start(&[], is);
        let at = |path: &str| self.root.join(path).display().to_string();
        facts.iter().all(|(ask, got)| {
            let ask = match ask {
                Ask::File(path) => Ask::File(at(path)),
                Ask::Link(path) => Ask::Link(at(path)),
                Ask::Dir(path, without) => Ask::Dir(at(path), without.clone()),
                Ask::Others(path, own) => Ask::Others(at(path), own.clone()),
                Ask::May(path, what) => Ask::May(at(path), what.clone()),
                _ => return true, // none of these names
            };
            answer::now(&ask) == *got
        })
    }
}

/// Threads that do nothing. Each stands for one of the work, whose calls the test makes in its place.
struct Threads {
    all: Vec<(i32, Sender<()>)>,
}

impl Threads {
    fn new(count: usize) -> Self {
        let one = |_| {
            let ((tells, told), (ends, until)) = (channel(), channel::<()>());
            std::thread::spawn(move || {
                tells.send(crate::guard::gettid()).unwrap();
                let _ = until.recv();
            });
            (told.recv().unwrap(), ends)
        };
        Self { all: (0..count).map(one).collect() }
    }
}

/// What can come next.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Next {
    /// The recorder takes the call with this number.
    Takes(usize),
    /// The kernel makes it or refuses it.
    Makes(usize),
    /// The recorder hears what the kernel gave for it.
    Hears(usize),
    /// A signal ends it before it did anything. The recorder hears that, and then the kernel makes it again.
    Again(usize),
    Comes,
}

/// What one order gave.
struct Run {
    order: Vec<Next>,
    learned: Vec<String>,
    facts: Vec<Fact>,
    gaps: Vec<String>,
}

impl Run {
    /// Whether the recorder heard of a refused call only after it took another one.
    fn is_late(&self, calls: &[Does]) -> bool {
        let at = |next: Next| self.order.iter().position(|one| *one == next);
        (0..calls.len())
            .any(|one| at(Next::Hears(one)).zip(at(Next::Takes(one + 1))).is_some_and(|(heard, next)| heard > next))
    }
}

/// Runs these calls once, with this at `n` before them. At each moment at which more than one thing can come next, `choose` takes one by how
/// many there are.
fn run(
    names: &Names,
    threads: &Threads,
    calls: &[Does],
    (was, stranger): (Stranger, Stranger),
    choose: &mut dyn FnMut(usize) -> usize,
) -> Run {
    names.start(&[], was);
    stranger.makes(&names.root);
    let world = World::new(Settings { root: names.root.clone(), ..Settings::default() }, &[], String::new());
    let take = |tid: i32, nr: c_long, paths: &[CString], flags: u64| {
        let args = match paths {
            [from, to] => [from.as_ptr() as u64, to.as_ptr() as u64, 0, 0, 0, 0],
            [path, ..] => [path.as_ptr() as u64, flags, 0o644, 0, 0, 0],
            [] => unreachable!(),
        };
        let call = Call { tid, nr: nr as i32, arch: ARCH_X86_64, args };
        world.take(&call);
        let asks = world.awaits(tid, call.nr);
        // The answer to the kernel. Only where the recorder waits for its word, a record waits for the recorder's.
        let does = world.doings.number();
        if asks.is_none()
            && let Some(number) = does
        {
            world.doings.ends(number, &call, true);
        }
        (call, asks, does)
    };
    let hears = |(call, asks, does): (Call, Option<Asks>, Option<u64>), gave: i64| {
        if let Some(asks) = asks {
            world.ended(&asks, Some(gave));
            does.into_iter().for_each(|number| world.doings.ends(number, &call, true));
        }
    };
    // What the unit moves later it makes itself, before anything else.
    let main = threads.all[calls.len()].0;
    let makes = |path: PathBuf, nr: c_long, flags: i32| {
        let path = [text(&path)];
        let taken = take(main, nr, &path, u64::from(flags.cast_unsigned()));
        let fd = gave(unsafe { syscall(nr, path[0].as_ptr(), flags, 0o755) });
        assert!(fd >= 0, "{path:?}: {fd}");
        if nr == SYS_open {
            assert_eq!(unsafe { libc::write(fd as i32, c"own".as_ptr().cast(), 3) }, 3);
        }
        hears(taken, fd);
        (nr == SYS_open).then(|| unsafe { close(fd as i32) });
    };
    for (at, (kind, _)) in calls.iter().enumerate() {
        let own = names.own(at);
        if *kind == MoveDir {
            makes(own.clone(), SYS_mkdir, 0o755);
            makes(own.join("f"), SYS_open, O_WRONLY | O_CREAT | O_EXCL);
        } else if *kind == MoveFile {
            makes(own, SYS_open, O_WRONLY | O_CREAT | O_EXCL);
        }
    }
    // The same call is at the same place in memory when it is made again.
    let called: Vec<_> = calls.iter().enumerate().map(|(at, (kind, _))| names.call(at, *kind)).collect();
    let (mut order, mut learned) = (Vec::new(), Vec::new());
    let mut open: BTreeMap<usize, (Call, Option<Asks>, Option<u64>)> = BTreeMap::new();
    let (mut answers, mut has_come) = (BTreeMap::new(), stranger == Stranger::Nobody);
    // One signal is enough.
    let (mut taken, mut made, mut was_ended) = (0, 0, false);
    let (mut held, mut is_changed) = (None, false);
    loop {
        // The word of each call that the kernel is through with, or the next call itself.
        let mut next: Vec<Next> = open.keys().filter(|at| **at < made).map(|at| Next::Hears(*at)).collect();
        if taken > made {
            next.push(Next::Makes(made));
            if open.contains_key(&made) && !was_ended {
                next.push(Next::Again(made));
            }
        } else if taken < calls.len() {
            next.push(Next::Takes(taken));
        }
        // Nobody asks for what comes after the last call. He writes only to what was there before the unit, and not in the moment in which
        // the unit changes that: the README says of both what the recorder does not see.
        let is_free = if was == Stranger::Nobody {
            fs::symlink_metadata(names.n()).is_err()
        } else {
            !is_changed && (taken == made || is_read(calls[made].0) || calls[made].1)
        };
        if !has_come && made < calls.len() && is_free {
            next.push(Next::Comes);
        }
        if next.is_empty() {
            break;
        }
        let one = next[if next.len() == 1 { 0 } else { choose(next.len()) }];
        order.push(one);
        match one {
            Next::Comes => {
                stranger.comes(&names.root);
                has_come = true;
            }
            Next::Takes(at) if calls[at].0 == Again => taken += 1,
            Next::Takes(at) => {
                let (nr, paths, flags) = &called[at];
                let all = take(threads.all[at].0, *nr, paths, *flags);
                taken += 1;
                if all.1.is_some() {
                    open.insert(at, all);
                }
            }
            Next::Makes(at) => {
                let (gave, says) = names.makes(at, calls[at], held);
                answers.insert(at, gave);
                is_changed |= gave >= 0 && !is_read(calls[at].0);
                held = if gave >= 3 && is_read(calls[at].0) { Some(gave) } else { held };
                learned.push(says);
                made += 1;
            }
            Next::Hears(at) => hears(open.remove(&at).unwrap(), answers[&at]),
            Next::Again(at) => {
                hears(open.remove(&at).unwrap(), -512);
                taken -= 1;
                was_ended = true;
            }
        }
    }
    let seen = world.seen_of(None, &[], &[]);
    for (at, gave) in answers {
        if called[at].0 == SYS_open && gave >= 0 {
            unsafe { close(gave as i32) };
        }
    }
    let facts = seen.asked.into_iter().chain(seen.shared.into_iter().flat_map(|(_, facts)| facts)).collect();
    // That the work has descriptors and variables of the test is none of this.
    let is_of_it = |gap: &String| ["moved: ", "process: ", "look: ", "call: "].iter().any(|kind| gap.starts_with(kind));
    Run { order, learned, facts, gaps: seen.gaps.into_iter().filter(is_of_it).collect() }
}

/// Which orders a test goes through.
#[derive(Clone, Copy)]
enum Which {
    All,
    /// So many of each group of calls: others in each group, and always the same ones in one group.
    Some(usize),
}

fn each(which: Which, calls: &[Does], mut goes: impl FnMut(&mut dyn FnMut(usize) -> usize)) {
    let Which::Some(count) = which else { return all(goes) };
    let mut state = calls.iter().fold(11, |state: u64, (kind, is_refused)| {
        state.wrapping_mul(1_099_511_628_211) ^ (*kind as u64 * 2 + u64::from(*is_refused))
    });
    for _ in 0..count {
        goes(&mut |below| {
            state = state.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
            (state >> 33) as usize % below
        });
    }
}

/// Each run that differs in what comes next somewhere.
fn all(mut goes: impl FnMut(&mut dyn FnMut(usize) -> usize)) {
    let mut path: Vec<(usize, usize)> = Vec::new();
    loop {
        let mut at = 0;
        goes(&mut |count| {
            if at == path.len() {
                path.push((0, count));
            }
            assert_eq!(path[at].1, count, "the same order is another one now");
            at += 1;
            path[at - 1].0
        });
        while path.last().is_some_and(|(taken, count)| taken + 1 == *count) {
            path.pop();
        }
        let Some((taken, _)) = path.last_mut() else { return };
        *taken += 1;
    }
}

/// What many runs gave.
#[derive(Default)]
struct Sums {
    runs: usize,
    /// Those that can be kept, and those of them in which somebody came.
    kept: [usize; 2],
    /// Those in which nobody came and that are not kept all the same, by each gap and by whether a word came late, with one of them.
    needless: BTreeMap<(bool, String), (usize, String)>,
    wrong: Vec<String>,
}

/// What the kernel said already for one group of calls: where the answers of a record hold, by those answers, and what the calls give then.
#[derive(Default)]
struct Said {
    holds: BTreeMap<(String, Stranger), bool>,
    learns: BTreeMap<Stranger, Vec<String>>,
}

impl Sums {
    fn add(
        &mut self,
        names: &Names,
        calls: &[Does],
        (had, stranger): (Stranger, Stranger),
        run: &Run,
        said: &mut Said,
    ) {
        self.runs += 1;
        if !run.gaps.is_empty() {
            if !run.order.contains(&Next::Comes) {
                // Without the place, and without how often.
                let why =
                    |gap: &String| gap.splitn(3, ": ").nth(2).unwrap_or(gap).split(" (").next().unwrap().to_owned();
                for why in run.gaps.iter().map(why).collect::<BTreeSet<_>>() {
                    let one = self.needless.entry((run.is_late(calls), why)).or_default();
                    *one = (one.0 + 1, format!("{calls:?}"));
                }
            }
            return;
        }
        self.kept[usize::from(run.order.contains(&Next::Comes))] += 1;
        let texts = ["A", "B", "C"];
        let all = texts.map(Stranger::File).into_iter().chain(texts.map(Stranger::Dir));
        let facts = format!("{:?}", run.facts);
        for was in all.chain([Stranger::Nobody]) {
            if *said.holds.entry((facts.clone(), was)).or_insert_with(|| names.hold(&run.facts, was)) {
                let learns = said.learns.entry(was).or_insert_with(|| names.learns(calls, was));
                if *learns != run.learned {
                    self.wrong.push(format!(
                        "{calls:?} after {had:?} and with {stranger:?}, in the order {:?}: it learned {:?}, and the record holds with {was:?} at the start, where it learns {learns:?}",
                        run.order, run.learned
                    ));
                    return;
                }
            }
        }
    }

    fn goes(&mut self, which: Which, names: &Names, threads: &Threads, calls: &[Does], scene: (Stranger, Stranger)) {
        let mut said = Said::default();
        each(which, calls, |choose| {
            let run = run(names, threads, calls, scene, choose);
            // Without him it is an order of nobody.
            if scene.1 == Stranger::Nobody || run.order.contains(&Next::Comes) {
                self.add(names, calls, scene, &run, &mut said);
            }
        });
    }

    fn and(mut self, other: Self) -> Self {
        self.runs += other.runs;
        self.kept = [self.kept[0] + other.kept[0], self.kept[1] + other.kept[1]];
        for (what, (times, calls)) in other.needless {
            let one = self.needless.entry(what).or_default();
            *one = (one.0 + times, calls);
        }
        self.wrong.extend(other.wrong);
        self
    }

    fn says(&self, what: &str) {
        println!(
            "{what}: {} orders, {} kept where nobody came and {} where somebody did, {} wrongly",
            self.runs,
            self.kept[0],
            self.kept[1],
            self.wrong.len()
        );
        for ((is_late, why), (times, calls)) in &self.needless {
            let when = if *is_late { ", a late word" } else { "" };
            println!("   not kept though nobody came{when}: {times} orders, as {calls}: {why}");
        }
        self.wrong.iter().take(12).for_each(|one| println!("   wrong: {one}"));
    }
}

/// Whether the kernel can refuse such a call for a reason of its own.
fn ways(kind: Kind) -> &'static [bool] {
    if matches!(kind, Read | ReadBelow) { &[false] } else { &[false, true] }
}

fn names(worker: usize) -> Names {
    static NEXT: AtomicUsize = AtomicUsize::new(0);
    let number = NEXT.fetch_add(1, Relaxed);
    let root = std::env::temp_dir().canonicalize().unwrap();
    let root = root.join(format!("observer-refused-{}-{worker}-{number}", std::process::id()));
    Names { root }
}

/// What is there before the unit, and what somebody else puts there or writes to it.
const EMPTY: &[(Stranger, Stranger)] = &[
    (Stranger::Nobody, Stranger::Nobody),
    (Stranger::Nobody, Stranger::File("B")),
    (Stranger::Nobody, Stranger::Dir("B")),
];
const FULL: &[(Stranger, Stranger)] = &[
    (Stranger::File("A"), Stranger::Nobody),
    (Stranger::File("A"), Stranger::File("B")),
    (Stranger::Dir("A"), Stranger::Nobody),
    (Stranger::Dir("A"), Stranger::Dir("B")),
];

/// `REFUSED_PART=2/8` is a run of its own: every eighth group of each test, from the second one on, with all of its orders. Of three calls
/// it is forty orders of each group.
fn part() -> Option<[usize; 2]> {
    let part = std::env::var("REFUSED_PART").ok()?;
    Some([0, 1].map(|n| part.split('/').nth(n).unwrap().parse().unwrap()))
}

/// Goes through orders of each of these groups of calls, many at once: through all of them in a [`part`], and else through so many as `few`
/// says for the group and for what is there before it.
fn goes_through(
    groups: &[Vec<Does>],
    all: Which,
    few: impl Fn(&[Does], Stranger) -> Which + Sync,
    scenes: &[(Stranger, Stranger)],
) -> Sums {
    let part = part();
    let (next, [first, step]) = (AtomicUsize::new(0), part.unwrap_or([1, 1]));
    let one = |worker: usize| {
        let (names, threads, mut sums) = (names(worker), Threads::new(5), Sums::default());
        loop {
            let at = first - 1 + step * next.fetch_add(1, Relaxed);
            let Some(calls) = groups.get(at / scenes.len()) else { break };
            let scene = scenes[at % scenes.len()];
            let which = if part.is_some() { all } else { few(calls, scene.0) };
            sums.goes(which, &names, &threads, calls, scene);
        }
        let _ = fs::remove_dir_all(&names.root);
        sums
    };
    std::thread::scope(|scope| {
        // An order waits for the clock of the files more than it works.
        let count = 3 * std::thread::available_parallelism().map_or(1, usize::from);
        let all: Vec<_> = (0..count).map(|worker| scope.spawn(move || one(worker))).collect();
        all.into_iter().map(|one| one.join().unwrap()).fold(Sums::default(), Sums::and)
    })
}

/// Each call in each way in which the kernel can answer it.
fn answered() -> Vec<Does> {
    ALL.iter().flat_map(|kind| ways(*kind).iter().map(|is_refused| (*kind, *is_refused))).collect()
}

/// Goes through these groups, each with a read after it: all orders of them in a [`part`], and else one order of every `step`-th group.
fn keeps_nothing_wrong(what: &str, groups: Vec<Vec<Does>>, all: Which, step: usize) {
    let with_a_read = |calls: Vec<Does>| [Read, ReadBelow].map(|last| [&calls[..], &[(last, false)]].concat());
    let step = if part().is_some() { 1 } else { step };
    let groups: Vec<_> = groups.into_iter().flat_map(with_a_read).step_by(step).collect();
    is_right(what, &goes_through(&groups, all, |_, _| Which::Some(1), EMPTY));
}

fn is_right(what: &str, sums: &Sums) {
    sums.says(what);
    // A small part can have no such group at all.
    assert!(part().is_some() || sums.kept.iter().all(|kept| *kept > 0), "nothing was kept, so this shows nothing");
    assert!(sums.wrong.is_empty(), "{} orders keep what somebody else put there", sums.wrong.len());
}

/// Each two calls for one name, and then a read. By default a few orders, which hold little: [`no_late_word_keeps_what_somebody_else_put_there`]
/// goes through all orders of the groups in which the order decides most.
#[test]
fn no_order_of_two_calls_for_one_name_keeps_what_somebody_else_put_there() {
    let all = answered();
    let groups = all.iter().flat_map(|one| all.iter().map(move |two| vec![*one, *two])).collect();
    keeps_nothing_wrong("two calls and a read", groups, Which::All, 3);
}

/// Each three calls. All orders of them are too many for anybody.
#[test]
fn no_order_of_three_calls_for_one_name_keeps_what_somebody_else_put_there() {
    let all = answered();
    let pairs = all.iter().flat_map(|one| all.iter().map(move |two| [*one, *two]));
    let groups = pairs.flat_map(|[one, two]| all.iter().map(move |three| vec![one, two, *three])).collect();
    keeps_nothing_wrong("three calls and a read", groups, Which::Some(40), 97);
}

/// The few groups in which a word that comes late decides: the kernel refuses a call, and another one comes before the recorder knows that. The
/// samples of the other two tests meet these orders hardly ever. In each of these groups a planted fault was found. A run takes all orders of
/// those with one call that changes something, and sixty of those with two, which have hundreds and in which each fault is red many times.
#[test]
fn no_late_word_keeps_what_somebody_else_put_there() {
    let groups = [
        // Two that are both refused: the later one must not bring back what the first one only was to make.
        [(Open, true), (Open, true), (Read, false)],
        [(Mkdir, true), (New, true), (Read, false)],
        // One that only looks there in between.
        [(Open, true), (Read, false), (Read, false)],
        [(MoveDir, true), (ReadBelow, false), (ReadBelow, false)],
        [(Empty, true), (Read, false), (Read, false)],
        // A directory that the kernel does not move.
        [(MoveDir, true), (Open, true), (ReadBelow, false)],
        // The kernel opens what somebody else put there, and the unit has read that and emptied it before the recorder looks.
        [(Open, false), (Read, false), (Empty, false)],
    ];
    let few = |calls: &[Does], _| if is_read(calls[1].0) { Which::All } else { Which::Some(60) };
    is_right("a late word", &goes_through(&groups.map(Vec::from), Which::All, few, EMPTY));
}

/// The unit reads what was there before it and keeps it open, or does not read it yet. Then comes each call that can change that place, and the
/// unit reads the file, by its descriptor or by its name. If the kernel refused the call, the place is the unit's as little as before.
/// Each run takes all orders of the groups in which a planted fault was found, and one order of each other group.
#[test]
fn no_refused_call_ends_the_look_at_what_was_there_before() {
    let changes = answered().into_iter().filter(|(kind, _)| !is_read(*kind)).chain([(Mode, false), (Mode, true)]);
    let firsts = |one: Does| [vec![one], vec![(Read, false), one], vec![(ReadBelow, false), one]];
    let lasts = |so_far: Vec<Does>| [Again, Read, ReadBelow].map(|last| [&so_far[..], &[(last, false)]].concat());
    let groups: Vec<_> = changes.flat_map(firsts).flat_map(lasts).collect();
    let was_found = |calls: &[Does], was| {
        matches!(
            (was, calls),
            (
                Stranger::File(_),
                [(Read, _), (Open | Empty | Mode | MoveFile | Unlink, true) | (MoveDir, _), (Again, _)]
                    | [.., (Open | Empty | Mode, true), (Read, _)]
            ) | (
                Stranger::Dir(_),
                [(ReadBelow, _), (OpenBelow, true) | (MoveDir, _), (Again, _)]
                    | [.., (OpenBelow, true) | (MoveDir, _), (ReadBelow, _)]
            )
        )
    };
    let few = |calls: &[Does], was| if was_found(calls, was) { Which::All } else { Which::Some(1) };
    is_right("there before", &goes_through(&groups, Which::All, few, FULL));
}
