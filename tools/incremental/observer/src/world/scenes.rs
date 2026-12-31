//! Scenes in which a change comes while a look of [`World::ask`] stands at a chosen moment. The record of the unit that looked has
//! the answer of after the change, or a gap, or a race: never the answer of before as a good one.
//!
//! A look is held up by a condition variable at one of the moments of [`Moment`], and the scene lets it go. Today [`World::ask`] holds
//! its lock at most of them. Then a change of the work waits for the look, since the recorder notes a call before the kernel makes it,
//! and only a stranger's change comes in between. Each run says which of the two it saw: `overtaken` where the change was made while
//! the look stood, `held off` where the change of a unit waited for the lock. Once the look is outside the lock, the second becomes
//! the first, and the same check of the record decides it.
//!
//! A fault that only these scenes plant shows that each of them can fail: with `LOOK_SCENES_FAULT=1` the unit that looks does so before
//! the lock ([`early`]), and its answer goes into the record as it is, with no check ([`taken_early`]).

use super::*;
use crate::filter::ARCH_X86_64;
use std::cell::RefCell;
use std::sync::Condvar;
use std::sync::mpsc;
use std::time::Duration;

/// A moment of [`World::ask`] at which a look can be held up.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Moment {
    /// The lock is taken, and nothing is looked at yet: neither the path nor a link on its way.
    Before,
    /// After the walk along the path, which looks at each link on the way, and before the look at what is at its end.
    Walked,
    /// Between two calls of one look: after the first look at what is at the path, and before the next one.
    Between,
    /// After the last look, before its answer is noted.
    After,
    /// After the answer is noted and the lock let go, before the links on the way are asked about.
    Ways,
    /// Where the unit misses what it made itself: the lock is let go, and the thread that makes it is through with that call.
    Missed,
    /// Where a call that changes something has worked out where the path leads, and has let the lock go to ask about the links on the
    /// way ([`World::way_with`]).
    Changes,
    /// After the look at one link on the way, before that at the next one ([`World::by_way_of`]).
    Link,
    /// The recorder has answered the call, and the kernel has not made it yet. The thread of the work stands there itself.
    Answered,
    /// The unit is over, and its record is to be made: before the facts of its own are asked once more ([`World::seen_of`]).
    Facts,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Stage {
    Waits,
    Stands,
    Goes,
}

/// Which looks a hold is for: those at a path, or all of one thread.
#[derive(Clone, Debug, PartialEq, Eq)]
enum Key {
    Path(Vec<u8>),
    Thread(i32),
}

impl Key {
    fn is_at(&self, path: &[u8]) -> bool {
        match self {
            Key::Path(at) => at == path,
            Key::Thread(tid) => *tid == unsafe { gettid() },
        }
    }
}

/// Each look that a scene holds up: where, when, how far it is, and how many looks still pass there before it.
type Holds = Vec<(Key, Moment, Stage, usize)>;

/// The looks that the scenes hold up, by the path and the moment. Each scene has paths of its own.
static HOLDS: Mutex<Holds> = Mutex::new(Vec::new());
/// Says each change of [`HOLDS`], and that a look is over.
static TURNED: Condvar = Condvar::new();

/// The tick of the clock that the file systems go by.
fn tick() -> (i64, i64) {
    let mut now: timespec = unsafe { std::mem::zeroed() };
    unsafe { clock_gettime(CLOCK_MONOTONIC_COARSE, &raw mut now) };
    (now.tv_sec, now.tv_nsec)
}

fn holds() -> MutexGuard<'static, Holds> {
    HOLDS.lock().unwrap_or_else(|held| held.into_inner())
}

fn stage_of(all: &Holds, key: &Key, moment: Moment) -> Option<Stage> {
    all.iter().find(|(at, when, ..)| at == key && *when == moment).map(|(_, _, stage, _)| *stage)
}

/// Holds up a look at this path at this moment, where a scene waits for one there, until the scene lets it go. Only the first
/// look that comes there stands.
pub fn stand(path: &[u8], moment: Moment) {
    PASSED.with_borrow_mut(|passed| {
        if let Some(passed) = passed {
            passed.push((path.to_vec(), moment, tick()));
        }
    });
    let mut all = holds();
    let Some(one) =
        all.iter_mut().find(|(at, when, stage, _)| at.is_at(path) && *when == moment && *stage == Stage::Waits)
    else {
        return;
    };
    if one.3 > 0 {
        one.3 -= 1;
        return;
    }
    one.2 = Stage::Stands;
    let key = one.0.clone();
    TURNED.notify_all();
    while stage_of(&all, &key, moment) == Some(Stage::Stands) {
        all = TURNED.wait(all).unwrap_or_else(|held| held.into_inner());
    }
}

fn set(all: &mut Holds, key: &Key, moment: Moment, stage: Stage) {
    for one in all.iter_mut().filter(|(at, when, ..)| at == key && *when == moment) {
        one.2 = stage;
    }
}

/// How long a scene waits for what has to come at once, so that a fault ends it and does not hang it.
const LIMIT: Duration = Duration::from_secs(20);

/// A look that a scene holds up.
struct Hold {
    key: Key,
    moment: Moment,
    /// Whether the look is over, wherever it went.
    is_over: AtomicBool,
}

impl Hold {
    fn at(path: &[u8], moment: Moment) -> Self {
        Self::after(0, path, moment)
    }

    /// The same, where so many looks pass there first.
    fn after(passing: usize, path: &[u8], moment: Moment) -> Self {
        Self::of(Key::Path(path.to_vec()), passing, moment)
    }

    fn of(key: Key, passing: usize, moment: Moment) -> Self {
        holds().push((key.clone(), moment, Stage::Waits, passing));
        Self { key, moment, is_over: AtomicBool::new(false) }
    }

    /// The same for each look of a thread, at whatever path.
    fn on(tid: i32, passing: usize, moment: Moment) -> Self {
        Self::of(Key::Thread(tid), passing, moment)
    }

    fn stage(&self, all: &Holds) -> Option<Stage> {
        stage_of(all, &self.key, self.moment)
    }

    /// The thread that looks is through.
    fn over(&self) {
        let _all = holds();
        self.is_over.store(true, SeqCst);
        TURNED.notify_all();
    }

    /// Waits until a look stands there. False where the look was over and never came there.
    fn stands(&self) -> bool {
        let is_waiting = |all: &mut Holds| self.stage(all) == Some(Stage::Waits) && !self.is_over.load(SeqCst);
        let (all, _) = TURNED.wait_timeout_while(holds(), LIMIT, is_waiting).unwrap_or_else(|held| held.into_inner());
        self.stage(&all) == Some(Stage::Stands)
    }

    fn still_stands(&self) -> bool {
        self.stage(&holds()) == Some(Stage::Stands)
    }

    fn go(&self) {
        set(&mut holds(), &self.key, self.moment, Stage::Goes);
        TURNED.notify_all();
    }
}

impl Drop for Hold {
    fn drop(&mut self) {
        // A look that still stands goes on.
        holds().retain(|(at, when, ..)| !(*at == self.key && *when == self.moment));
        TURNED.notify_all();
    }
}

thread_local! {
    /// Where the looks of this thread came by, and at which tick of the clock, while a scene writes that down.
    static PASSED: RefCell<Option<Passed>> = const { RefCell::new(None) };
}

/// Where looks came by: the path, the moment, and the tick of the clock.
type Passed = Vec<(Vec<u8>, Moment, (i64, i64))>;

/// Makes these calls on this thread, and says where its looks came by, each with the tick of the clock when it came there.
fn passes(calls: impl FnOnce()) -> Passed {
    PASSED.set(Some(Vec::new()));
    calls();
    PASSED.take().unwrap_or_default()
}

/// Where the units say that they begin and end.
const MARK: &str = "/of-the-look-scenes";

/// A world with two units that run beside each other: `a` looks, and `b` can change something. Each thread of a scene says for
/// which of them it works.
struct Two {
    world: World,
    me: i32,
    a: usize,
    b: usize,
    root: PathBuf,
}

impl Two {
    fn new() -> Self {
        static NEXT: AtomicUsize = AtomicUsize::new(0);
        let settings = Settings { mark: Some(MARK.into()), ..Settings::default() };
        let world = World::new(settings, &[], String::new());
        // Only a recorder that watches a work sees that look, and here nobody watches.
        world.state().canary = true;
        let me = std::process::id().cast_signed();
        world.begins(me);
        let [a, b] = ["a", "b"].map(|unit| {
            world.state().spans.look(me, format!("{MARK}/begin/{unit}").as_bytes());
            world.state().spans.span_of(unit).expect("the unit began")
        });
        let at = format!("observer-look-{}-{}", std::process::id(), NEXT.fetch_add(1, SeqCst));
        let root = std::env::temp_dir().join(at);
        std::fs::create_dir_all(&root).unwrap();
        let root = root.canonicalize().unwrap();
        Self { world, me, a, b, root }
    }

    fn at(&self, name: &str) -> Vec<u8> {
        self.root.join(name).as_os_str().as_encoded_bytes().to_vec()
    }

    /// This thread works for the unit from now on.
    fn works_for(&self, unit: usize) -> i32 {
        let tid = unsafe { gettid() };
        self.world.state().spans.starts(tid, Some(unit));
        tid
    }

    fn ends(&self, unit: &str) {
        self.world.state().spans.look(self.me, format!("{MARK}/end/{unit}").as_bytes());
    }

    /// Ends `a` and gives its record.
    fn record(&self) -> Seen {
        self.ends("a");
        self.world.seen_of(Some("a"), &[], &[])
    }
}

impl Drop for Two {
    fn drop(&mut self) {
        // A scene can have taken the right to go through a directory.
        fn open(dir: &Path) {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o755));
            for one in std::fs::read_dir(dir).into_iter().flatten().flatten() {
                if one.file_type().is_ok_and(|kind| kind.is_dir()) {
                    open(&one.path());
                }
            }
        }
        open(&self.root);
        let _ = std::fs::remove_dir_all(&self.root);
    }
}

mod search;
