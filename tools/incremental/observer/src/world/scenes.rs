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
    /// After the look at what another unit was told, which comes without the lock, and before the lock is taken again.
    Early,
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
            passed.push((path.to_vec(), moment, mem::tick()));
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
    /// Whether the looks of this thread have the planted fault.
    static EARLY: Cell<bool> = const { Cell::new(false) };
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

/// Whether this run of the scenes plants the fault.
fn is_planted() -> bool {
    std::env::var_os("LOOK_SCENES_FAULT").is_some_and(|value| value == "1")
}

/// A look that came before the lock, with what it could not see.
pub type Early = (Answers, Option<(&'static str, String)>);

/// The planted fault, where this thread has it: the look comes before [`World::ask`] takes its lock, and the content of a file is read
/// at once. It stands at [`Moment::After`] there.
pub fn early(world: &World, path: &[u8], kind: u8, look: Look) -> Option<Early> {
    if !EARLY.get() {
        return None;
    }
    let right = if right(kind).is_some() { kind } else { 0 };
    let mut had = Answers { path: path.to_vec(), right, ..Answers::default() };
    let gap = look(world, &mut had);
    world.settle(&mut had);
    stand(path, Moment::After);
    Some((had, gap))
}

/// The rest of the planted fault: the answer of that look is the version's, and nobody asks again whether it holds. Gives what the look
/// could not see, where there was such a look.
pub fn taken_early(
    early: &mut Option<Early>,
    state: &mut State,
    place: usize,
    kind: u8,
) -> Option<Option<(&'static str, String)>> {
    let (had, gap) = early.take()?;
    let key = key(&had.path, kind).into_owned();
    let was = &mut state.answers[place];
    let (leads, by) = (std::mem::take(&mut was.leads), was.by);
    *was = Answers { leads, by, closed: true, ..had };
    if state.places.get(&key) == Some(&place) {
        state.places.remove(&key);
    }
    Some(gap)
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
            world.state().mark(me, format!("{MARK}/begin/{unit}").as_bytes());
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
        self.world.state().mark(self.me, format!("{MARK}/end/{unit}").as_bytes());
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

/// Who makes a change.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Who {
    /// A thread of unit `b`, whose calls the recorder hears before the kernel makes them. It ends right after the change.
    Unit,
    /// Somebody whom the recorder never hears.
    Stranger,
}

/// Whoever makes a change in a scene.
struct By<'a> {
    world: &'a World,
    /// The thread, where it is one of the work.
    tid: Option<i32>,
}

impl By<'_> {
    /// The recorder hears a call of the work, before the kernel makes it. A stranger makes none that it hears.
    fn hears(&self, what: impl FnOnce(&World, i32)) {
        let Some(tid) = self.tid else { return };
        let call = Call { tid, nr: SYS_openat as i32, arch: ARCH_X86_64, args: [0; 6] };
        self.world.doings.comes(&call);
        what(self.world, tid);
        // The next call of the thread says that the kernel made this one.
        self.world.doings.comes(&call);
    }
}

/// What unit `a` asks, how, and what changes there while its look stands.
struct Scene<'a> {
    /// Which case of the scene this is.
    case: &'a str,
    /// The question in the record.
    ask: Ask,
    /// The calls of `a`.
    look: &'a (dyn Fn(&World, i32) + Sync),
    /// The change, with each call that the recorder hears before the kernel's part of it.
    change: &'a (dyn Fn(&By) + Sync),
}

/// Lets `a` look and holds the look up at this path and moment, lets `who` make the change meanwhile, and gives whether the change
/// came while the look stood, with the record of `a`.
fn run(two: &Two, scene: &Scene, (path, moment): (&[u8], Moment), who: Who) -> (bool, Seen) {
    let hold = Hold::at(path, moment);
    let overtaken = std::thread::scope(|scope| {
        let looks = scope.spawn(|| {
            let tid = two.works_for(two.a);
            EARLY.set(is_planted());
            (scene.look)(&two.world, tid);
            hold.over();
        });
        assert!(hold.stands(), "{}: the look never came to {moment:?} at {}", scene.case, answer::text(path));
        // Nothing else holds the lock in a scene.
        let is_held = two.world.st.try_lock().is_err();
        let (says, heard) = mpsc::channel();
        let changes = scope.spawn(move || {
            let tid = (who == Who::Unit).then(|| two.works_for(two.b));
            (scene.change)(&By { world: &two.world, tid });
            let _ = says.send("changed");
            two.ends("b");
            let _ = says.send("ended");
        });
        let waits_for = match (who, is_held) {
            (Who::Stranger, _) => Some("changed"),
            // The unit ends while the look stands too. Else a race says it already.
            (Who::Unit, false) => Some("ended"),
            (Who::Unit, true) => None,
        };
        if let Some(one) = waits_for {
            while heard.recv_timeout(LIMIT).expect("the change did not wait for the look, and did not end") != one {}
            assert!(hold.still_stands(), "{}: the look went on before the change came", scene.case);
        }
        hold.go();
        looks.join().unwrap();
        changes.join().unwrap();
        waits_for.is_some()
    });
    (overtaken, two.record())
}

/// The answer that a record has to a question, where it has one.
fn answer_in<'a>(seen: &'a Seen, ask: &Ask) -> Option<&'a Got> {
    let is_it = |one: &Ask| match (one, ask) {
        (Ask::Dir(one, _), Ask::Dir(other, _)) => one == other,
        (one, other) => one == other,
    };
    let facts = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
    facts.into_iter().find(|(one, _)| is_it(one)).map(|(_, got)| got)
}

/// What the record of a look that a change overtook says: the answer of after the change, or that it may not be kept. An error where
/// it keeps the answer of before, or no answer.
fn judge(seen: &Seen, ask: &Ask, old: &Got, new: &Got) -> Result<String, String> {
    if let Some(why) = seen.missing() {
        return Ok(format!("not kept: {why}"));
    }
    match answer_in(seen, ask) {
        Some(got) if got == new => Ok("kept, with the answer of after the change".to_owned()),
        Some(got) if got == old => Err(format!("kept, with the answer of before the change: {ask:?} {got:?}")),
        Some(got) => Err(format!("kept, with another answer: {ask:?} {got:?}")),
        None => Err(format!("kept, without the question {ask:?}: {:?}", seen.asked)),
    }
}

/// The same where nothing changed there: the plain answer, and nothing missing.
fn judge_plain(seen: &Seen, ask: &Ask, plain: &Got) -> Result<String, String> {
    if let Some(why) = seen.missing() {
        return Err(format!("not kept, though nothing changed there: {why}"));
    }
    match answer_in(seen, ask) {
        Some(got) if got == plain => Ok("kept, with the plain answer".to_owned()),
        got => Err(format!("kept, with {got:?} for {ask:?}, though nothing changed there")),
    }
}

/// The same where unit `b` has the file open for writing: `a` raced with it.
fn judge_raced(seen: &Seen) -> Result<String, String> {
    match seen.raced.iter().find(|one| one.unit == "b") {
        Some(Raced { path, .. }) => Ok(format!("not kept: raced with b, which has {path} open for writing")),
        None => Err(format!("no race with b, which has the file open for writing: {:?}", seen.missing())),
    }
}

/// A change that touches nothing that `a` looks at: a write to a file in a directory of its own.
fn elsewhere(two: &Two) -> Vec<u8> {
    std::fs::create_dir_all(two.root.join("elsewhere")).unwrap();
    let other = two.at("elsewhere/other");
    std::fs::write(answer::path(&other), "other").unwrap();
    other
}

/// Plays one case of a scene, each run in a world of its own: at each of its moments, with each of these changes. `None` is a change
/// elsewhere, which has to leave the plain answer. Notes a line for each run, and each one that kept what it may not.
fn play(prepare: &dyn Fn(&Two) -> Prepared, changes: &[Option<Who>], lines: &mut Vec<String>, bad: &mut Vec<String>) {
    let count = prepare(&Two::new()).stands.len();
    for at in 0..count {
        for who in changes {
            let two = Two::new();
            let prepared = prepare(&two);
            let other = elsewhere(&two);
            let (path, moment) = prepared.stands[at].clone();
            let old = (prepared.now)();
            let change_elsewhere = |by: &By| {
                by.hears(|world, tid| world.write(tid, &other));
                write(&other, "changed");
            };
            let scene = Scene {
                case: &prepared.case,
                ask: prepared.ask.clone(),
                look: &*prepared.look,
                change: if who.is_some() { &*prepared.change } else { &change_elsewhere },
            };
            let (overtaken, seen) = run(&two, &scene, (&path, moment), who.unwrap_or(Who::Unit));
            let new = (prepared.now)();
            let said = match who {
                None if prepared.is_open_beside => judge_raced(&seen),
                None => judge_plain(&seen, &scene.ask, &old),
                Some(_) if new == old => {
                    Err(format!("the change left the answer as it was ({old:?}), so this shows nothing"))
                }
                Some(_) => judge(&seen, &scene.ask, &old, &new),
            };
            let by = match who {
                None => "elsewhere",
                Some(Who::Unit) => "unit",
                Some(Who::Stranger) => "stranger",
            };
            let how = if overtaken { "overtaken" } else { "held off" };
            let what =
                format!("{} at {moment:?}, by {by}: {how}; {}", prepared.case, said.as_ref().unwrap_or_else(|why| why));
            if said.is_err() {
                bad.push(what.clone());
            }
            lines.push(what);
        }
    }
}

/// The look of a case, made by a thread of `a`.
type LookOf = Box<dyn Fn(&World, i32) + Sync>;

/// One case of a scene, made for one world.
struct Prepared {
    case: String,
    ask: Ask,
    look: LookOf,
    now: Box<dyn Fn() -> Got + Sync>,
    change: Box<dyn Fn(&By) + Sync>,
    stands: Vec<(Vec<u8>, Moment)>,
    /// Unit `b` has the file open for writing, by a call that the recorder heard. Then `a` raced with it, whatever changed.
    is_open_beside: bool,
}

/// Prints each run, and panics with those that kept what they may not.
fn verdict(scene: &str, lines: &[String], bad: &[String]) {
    for line in lines {
        println!("{scene}: {line}");
    }
    let planted = if is_planted() { " (with the planted fault)" } else { "" };
    println!("{scene}: {} of {} runs held{planted}", lines.len() - bad.len(), lines.len());
    assert!(
        bad.is_empty(),
        "{scene}{planted}: {} of {} runs kept what they may not:\n{}",
        bad.len(),
        lines.len(),
        bad.join("\n")
    );
}

fn file_now(path: Vec<u8>) -> Box<dyn Fn() -> Got + Sync> {
    Box::new(move || answer::file(&path, &answer::stat(&path, true)))
}

fn link_now(path: Vec<u8>) -> Box<dyn Fn() -> Got + Sync> {
    Box::new(move || answer::link(&path, &answer::stat(&path, false)))
}

fn names_now(path: Vec<u8>) -> Box<dyn Fn() -> Got + Sync> {
    Box::new(move || match answer::names(&path) {
        Ok(mut names) => {
            names.sort_unstable();
            Got::Found(answer::list(&names))
        }
        Err(error) => answer::from(error),
    })
}

fn may_now(path: Vec<u8>, right: &'static str) -> Box<dyn Fn() -> Got + Sync> {
    Box::new(move || answer::may(&path, right))
}

fn file_ask(path: &[u8]) -> Ask {
    Ask::File(answer::text(path))
}

const ALL: [Moment; 5] = [Moment::Before, Moment::Walked, Moment::Between, Moment::After, Moment::Ways];

fn at_all(path: &[u8], moments: &[Moment]) -> Vec<(Vec<u8>, Moment)> {
    moments.iter().map(|moment| (path.to_vec(), *moment)).collect()
}

fn write(at: &[u8], what: &str) {
    std::fs::write(answer::path(at), what).unwrap();
}

/// A look at a file: its question, its calls and its answer.
fn looks_at_file(case: &str, path: Vec<u8>, change: Box<dyn Fn(&By) + Sync>, moments: &[Moment]) -> Prepared {
    Prepared {
        case: case.to_owned(),
        ask: file_ask(&path),
        look: Box::new({
            let path = path.clone();
            move |world: &World, tid| world.look(tid, &path)
        }),
        now: file_now(path.clone()),
        change,
        stands: at_all(&path, moments),
        is_open_beside: false,
    }
}

/// The unit, or a stranger, writes to a file.
fn writes(at: Vec<u8>, what: &'static str) -> Box<dyn Fn(&By) + Sync> {
    Box::new(move |by: &By| {
        by.hears(|world, tid| world.write(tid, &at));
        write(&at, what);
    })
}

/// h: with nothing changed meanwhile at the place, each kind of look has the plain answer, and the record lacks nothing, also where
/// a unit beside changed something else and ended while the look stood.
#[test]
fn nothing_changed_while_a_look_stood_leaves_the_plain_answer_and_no_gap() {
    let (mut lines, mut bad) = (Vec::new(), Vec::new());
    let cases: [&dyn Fn(&Two) -> Prepared; 4] = [
        &|two| {
            let f = two.at("f");
            write(&f, "one");
            looks_at_file("file", f, Box::new(|_: &By| {}), &ALL)
        },
        &|two| {
            std::os::unix::fs::symlink("f", two.root.join("ln")).unwrap();
            let ln = two.at("ln");
            Prepared {
                case: "link".to_owned(),
                ask: Ask::Link(answer::text(&ln)),
                look: Box::new({
                    let ln = ln.clone();
                    move |world: &World, tid| {
                        world.itself(tid, &ln);
                    }
                }),
                now: link_now(ln.clone()),
                change: Box::new(|_: &By| {}),
                stands: at_all(&ln, &ALL),
                is_open_beside: false,
            }
        },
        &|two| {
            std::fs::create_dir(two.root.join("d")).unwrap();
            write(&two.at("d/x"), "x");
            let d = two.at("d");
            Prepared {
                case: "names".to_owned(),
                ask: Ask::Dir(answer::text(&d), Vec::new()),
                look: Box::new({
                    let d = d.clone();
                    move |world: &World, tid| world.names(tid, &d)
                }),
                now: names_now(d.clone()),
                change: Box::new(|_: &By| {}),
                stands: at_all(&d, &ALL),
                is_open_beside: false,
            }
        },
        &|two| {
            write(&two.at("f"), "one");
            let f = two.at("f");
            Prepared {
                case: "right".to_owned(),
                ask: Ask::May(answer::text(&f), "read".to_owned()),
                look: Box::new({
                    let f = f.clone();
                    move |world: &World, tid| world.right(tid, &f, READ)
                }),
                now: may_now(f.clone(), "read"),
                change: Box::new(|_: &By| {}),
                stands: at_all(&f, &[Moment::Before, Moment::Walked, Moment::After, Moment::Ways]),
                is_open_beside: false,
            }
        },
    ];
    for prepare in cases {
        play(prepare, &[None], &mut lines, &mut bad);
    }
    verdict("h", &lines, &bad);
}

/// The scenes in which `a` looks at one file and the change is by another path, or at a directory or link on the way.
fn file_scene(name: &str, cases: &[&dyn Fn(&Two) -> Prepared]) {
    let (mut lines, mut bad) = (Vec::new(), Vec::new());
    for prepare in cases {
        play(*prepare, &[None, Some(Who::Unit), Some(Who::Stranger)], &mut lines, &mut bad);
    }
    verdict(name, &lines, &bad);
}

fn dir(two: &Two, name: &str) {
    std::fs::create_dir_all(two.root.join(name)).unwrap();
}

fn link(two: &Two, text: &str, name: &str) {
    std::os::unix::fs::symlink(text, two.root.join(name)).unwrap();
}

/// a: `a` looks at a file by another path than the one by which it changes meanwhile: a symbolic link, a hard link, `..`, and a link
/// of `/proc` to a directory that the process has open.
#[test]
fn a_file_changed_by_another_path_while_its_look_stood_is_not_kept_as_it_was() {
    println!(
        "a: UNKNOWN: no case with a bind mount: a mount of its own needs a mount namespace of its own, and only a process with one \
         thread may make one, which a test is not"
    );
    let file = |two: &Two| {
        write(&two.at("f"), "one");
        writes(two.at("f"), "two")
    };
    file_scene(
        "a",
        &[
            &|two| {
                let change = file(two);
                link(two, "f", "ln");
                looks_at_file("by a symbolic link", two.at("ln"), change, &ALL)
            },
            &|two| {
                let change = file(two);
                std::fs::hard_link(two.root.join("f"), two.root.join("hl")).unwrap();
                looks_at_file("by a hard link", two.at("hl"), change, &ALL)
            },
            &|two| {
                let change = file(two);
                dir(two, "d");
                looks_at_file("by ..", two.at("d/../f"), change, &ALL)
            },
            &|two| {
                let change = file(two);
                // The directory is open as long as the look can come, and the link of `/proc` leads there.
                let open = std::fs::File::open(&two.root).unwrap();
                let path = format!("/proc/self/fd/{}/f", std::os::fd::AsRawFd::as_raw_fd(&open)).into_bytes();
                let mut prepared = looks_at_file("by /proc/self/fd", path.clone(), change, &ALL);
                prepared.look = Box::new(move |world: &World, tid| {
                    let _open = &open;
                    world.look(tid, &path);
                });
                prepared
            },
        ],
    );
}

/// b: a directory on the way to the file is moved, taken away, or replaced by a link.
#[test]
fn a_directory_on_the_way_moved_or_taken_while_a_look_stood_is_not_kept_as_it_was() {
    let files = |two: &Two| {
        dir(two, "d");
        write(&two.at("d/f"), "one");
        dir(two, "e");
        write(&two.at("e/f"), "two");
    };
    file_scene(
        "b",
        &[
            &|two| {
                files(two);
                let (d, gone) = (two.at("d"), two.at("gone"));
                let change = move |by: &By| {
                    by.hears(|world, tid| world.rename(tid, &d, &gone, false));
                    std::fs::rename(answer::path(&d), answer::path(&gone)).unwrap();
                };
                looks_at_file("moved", two.at("d/f"), Box::new(change), &ALL)
            },
            &|two| {
                files(two);
                let (d, f) = (two.at("d"), two.at("d/f"));
                let change = move |by: &By| {
                    by.hears(|world, tid| world.take_away(tid, &f, false));
                    std::fs::remove_file(answer::path(&f)).unwrap();
                    by.hears(|world, tid| world.take_away(tid, &d, true));
                    std::fs::remove_dir(answer::path(&d)).unwrap();
                };
                looks_at_file("taken away", two.at("d/f"), Box::new(change), &ALL)
            },
            &|two| {
                files(two);
                let (d, gone) = (two.at("d"), two.at("gone"));
                let change = move |by: &By| {
                    by.hears(|world, tid| world.rename(tid, &d, &gone, false));
                    std::fs::rename(answer::path(&d), answer::path(&gone)).unwrap();
                    by.hears(|world, tid| world.make(tid, &d, true));
                    std::os::unix::fs::symlink("e", answer::path(&d)).unwrap();
                };
                looks_at_file("replaced by a link", two.at("d/f"), Box::new(change), &ALL)
            },
        ],
    );
}

/// A listing of the directory `d`, which has the name `x`.
fn lists(two: &Two, case: &str, change: Box<dyn Fn(&By) + Sync>) -> Prepared {
    dir(two, "d");
    write(&two.at("d/x"), "x");
    let d = two.at("d");
    Prepared {
        case: case.to_owned(),
        ask: Ask::Dir(answer::text(&d), Vec::new()),
        look: Box::new({
            let d = d.clone();
            move |world: &World, tid| world.names(tid, &d)
        }),
        now: names_now(d.clone()),
        change,
        stands: at_all(&d, &ALL),
        is_open_beside: false,
    }
}

/// c: a name comes to the directory that is listed, or goes from it.
#[test]
fn a_name_that_came_or_went_while_a_listing_stood_is_not_kept_as_it_was() {
    file_scene(
        "c",
        &[
            &|two| {
                let y = two.at("d/y");
                let change = move |by: &By| {
                    by.hears(|world, tid| world.open(tid, &y, O_CREAT | O_EXCL | O_WRONLY));
                    write(&y, "y");
                };
                lists(two, "a name comes", Box::new(change))
            },
            &|two| {
                let x = two.at("d/x");
                let change = move |by: &By| {
                    by.hears(|world, tid| world.take_away(tid, &x, false));
                    std::fs::remove_file(answer::path(&x)).unwrap();
                };
                lists(two, "a name goes", Box::new(change))
            },
        ],
    );
}

/// d: who may go through a directory above the file changes. Another owner needs root.
#[test]
fn rights_above_that_changed_while_a_look_stood_are_not_kept_as_they_were() {
    let user = unsafe { geteuid() };
    if user != 0 {
        println!(
            "d: UNKNOWN: no case with another owner: only root may give a directory to somebody else, and this is user {user}"
        );
    }
    file_scene(
        "d",
        &[&|two| {
            dir(two, "d");
            write(&two.at("d/f"), "one");
            let (d, f) = (two.at("d"), two.at("d/f"));
            let change = move |by: &By| {
                use std::os::unix::fs::PermissionsExt;
                by.hears(|world, tid| world.sets_rights(tid, &d));
                std::fs::set_permissions(answer::path(&d), std::fs::Permissions::from_mode(0o600)).unwrap();
            };
            Prepared {
                case: "nobody may go through it".to_owned(),
                ask: Ask::May(answer::text(&f), "read".to_owned()),
                look: Box::new({
                    let f = f.clone();
                    move |world: &World, tid| world.right(tid, &f, READ)
                }),
                now: may_now(f.clone(), "read"),
                change: Box::new(change),
                stands: at_all(&f, &[Moment::Before, Moment::Walked, Moment::After, Moment::Ways]),
                is_open_beside: false,
            }
        }],
    );
}

/// e: the link `ln` on the way leads to `one` when the walk along the path looks at it, and to `two` once the look at the file comes.
#[test]
fn a_link_on_the_way_turned_between_its_look_and_that_at_the_file_is_not_kept_as_it_was() {
    file_scene(
        "e",
        &[&|two| {
            for (name, what) in [("one", "one"), ("two", "two")] {
                dir(two, name);
                write(&two.at(&format!("{name}/f")), what);
            }
            link(two, "one", "ln");
            link(two, "two", "ln.new");
            let (new, ln) = (two.at("ln.new"), two.at("ln"));
            let change = move |by: &By| {
                by.hears(|world, tid| world.rename(tid, &new, &ln, true));
                std::fs::rename(answer::path(&new), answer::path(&ln)).unwrap();
            };
            looks_at_file("turned", two.at("ln/f"), Box::new(change), &ALL)
        }],
    );
}

/// The link `ln` leads to `one`, and `ln.new` to `two`: the change puts the second in the place of the first.
fn turns(two: &Two, ln: &str) -> Box<dyn Fn(&By) + Sync> {
    let (new, ln) = (two.at(&format!("{ln}.new")), two.at(ln));
    Box::new(move |by: &By| {
        by.hears(|world, tid| world.rename(tid, &new, &ln, true));
        std::fs::rename(answer::path(&new), answer::path(&ln)).unwrap();
    })
}

/// f: a look of several calls, and the change comes between two of them: the look at a file and the read of what it holds, the look
/// at a link and the read of where it leads, and the two links on the way `l1` and `l2`.
#[test]
fn a_change_between_two_calls_of_one_look_is_no_mixture_kept_as_good() {
    file_scene(
        "f",
        &[
            &|two| {
                write(&two.at("f"), "one");
                looks_at_file("a file", two.at("f"), writes(two.at("f"), "two"), &[Moment::Between])
            },
            &|two| {
                link(two, "one", "ln");
                link(two, "two", "ln.new");
                let ln = two.at("ln");
                Prepared {
                    case: "a link".to_owned(),
                    ask: Ask::Link(answer::text(&ln)),
                    look: Box::new({
                        let ln = ln.clone();
                        move |world: &World, tid| {
                            world.itself(tid, &ln);
                        }
                    }),
                    now: link_now(ln.clone()),
                    change: turns(two, "ln"),
                    stands: at_all(&ln, &[Moment::Between]),
                    is_open_beside: false,
                }
            },
            &|two| {
                for (name, what) in [("one", "one"), ("two", "two")] {
                    dir(two, name);
                    write(&two.at(&format!("{name}/f")), what);
                }
                link(two, "l2", "l1");
                link(two, "one", "l2");
                link(two, "two", "l2.new");
                let mut prepared = looks_at_file("two links", two.at("l1/f"), turns(two, "l2"), &[Moment::Ways]);
                prepared.stands.extend([(two.at("l1"), Moment::Ways), (two.at("l2"), Moment::Before)]);
                prepared
            },
        ],
    );
}

/// g: somebody has the file open for writing, or mapped, when `a` looks, and writes to it with no call that names it. Where the recorder
/// heard unit `b` open it, `b` can write at any time, so the record of `a` is not kept even where nothing changed; where it heard no
/// such open, as of a file that a process from before the run holds, the write is found as a stranger's.
#[test]
fn a_file_that_somebody_has_open_or_mapped_and_writes_while_its_look_stood_is_not_kept_as_it_was() {
    use std::os::unix::fs::FileExt;
    let opens = |two: &Two, case: &str, mapped: bool, is_heard: bool| {
        let f = two.at("f");
        write(&f, "one");
        let file = std::fs::File::options().read(true).write(true).open(answer::path(&f)).unwrap();
        if is_heard {
            let tid = two.works_for(two.b);
            By { world: &two.world, tid: Some(tid) }.hears(|world, tid| world.open(tid, &f, O_RDWR));
        }
        let change: Box<dyn Fn(&By) + Sync> = if mapped {
            let fd = std::os::fd::AsRawFd::as_raw_fd(&file);
            let map = unsafe { mmap(std::ptr::null_mut(), 3, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0) };
            assert_ne!(map, MAP_FAILED);
            let map = map as usize;
            Box::new(move |_: &By| {
                let _file = &file;
                for (at, byte) in b"two".iter().enumerate() {
                    unsafe { (map as *mut u8).add(at).write_volatile(*byte) };
                }
            })
        } else {
            Box::new(move |_: &By| file.write_all_at(b"two", 0).unwrap())
        };
        let mut prepared = looks_at_file(case, f, change, &ALL);
        prepared.is_open_beside = is_heard;
        prepared
    };
    file_scene(
        "g",
        &[
            &|two| opens(two, "open for writing", false, false),
            &|two| opens(two, "mapped", true, false),
            &|two| opens(two, "open for writing by b", false, true),
            &|two| opens(two, "mapped by b", true, true),
        ],
    );
}

/// Lets `a` make its call on a thread of its own, and holds it up where `hold` says; meanwhile lets `change` run on another thread,
/// which works for `by` or for nobody, and waits until it is through. A thread of a unit takes the lock to begin, so it comes
/// through only where the call let the lock go.
fn meanwhile(
    two: &Two,
    hold: &Hold,
    by: Option<usize>,
    calls: &(dyn Fn(i32) + Sync),
    change: &(dyn Fn(i32) + Sync),
) -> Result<(), String> {
    std::thread::scope(|scope| {
        let looks = scope.spawn(|| {
            let tid = two.works_for(two.a);
            EARLY.set(is_planted());
            calls(tid);
            hold.over();
        });
        if !hold.stands() {
            looks.join().unwrap();
            return Err(format!("the call never came to {:?} at {:?}", hold.moment, hold.key));
        }
        let is_held = two.world.st.try_lock().is_err();
        let (says, heard) = mpsc::channel();
        let changes = scope.spawn(move || {
            // A stranger needs no lock, so it comes also where the call holds it.
            let tid = by.map_or_else(|| unsafe { libc::gettid() }, |by| two.works_for(by));
            change(tid);
            let _ = says.send(());
        });
        let came = heard.recv_timeout(LIMIT).is_ok() && hold.still_stands();
        hold.go();
        looks.join().unwrap();
        changes.join().unwrap();
        match (came, is_held) {
            (true, _) => Ok(()),
            (false, true) => {
                Err("the change waited for the lock, which the call held where it was to be let go".to_owned())
            }
            (false, false) => Err("the change did not come while the call stood".to_owned()),
        }
    })
}

/// i: [`World::ask`] finds that `a` made `p` and that it is gone, so it lets its lock go and waits for the thread of `a` that makes it
/// ([`mem::until_made`]). Meanwhile another thread of `a` changes the same path: it puts a link to the file `out/q` there, which
/// nobody of the work made, or it writes to it. The record has what is there after that, or a gap. Not what was there before the wait:
/// neither the place of `a`'s own with no question, nor that nothing is at `p`. Once more as a control, where the change comes before
/// the look, so that nobody waits.
#[test]
fn a_change_by_another_thread_while_a_look_waits_for_what_the_unit_makes_is_not_kept_as_it_was() {
    let (mut lines, mut bad) = (Vec::new(), Vec::new());
    for (case, is_link) in [("a link to a file outside", true), ("a write", false)] {
        for waits in [true, false] {
            let two = Two::new();
            dir(&two, "out");
            write(&two.at("out/q"), "outside");
            let (p, q) = (two.at("p"), two.at("out/q"));
            let outside = (file_now(q.clone()))();
            // A thread of `a` makes `p`: the recorder hears the call, and the kernel has not made it yet.
            let maker = two.works_for(two.a);
            By { world: &two.world, tid: Some(maker) }.hears(|world, tid| world.make(tid, &p, false));
            // Something else came into the directory since that call, so `p` may have come and gone, or the call is under way.
            write(&two.at("other"), "other");
            let change = |tid: i32| {
                // The kernel makes the first call, and then the other thread changes what it made.
                write(&p, "made");
                let by = By { world: &two.world, tid: Some(tid) };
                if is_link {
                    let new = two.at("p.new");
                    by.hears(|world, tid| world.make(tid, &new, true));
                    std::os::unix::fs::symlink("out/q", answer::path(&new)).unwrap();
                    by.hears(|world, tid| world.rename(tid, &new, &p, true));
                    std::fs::rename(answer::path(&new), answer::path(&p)).unwrap();
                } else {
                    by.hears(|world, tid| world.write(tid, &p));
                    write(&p, "written");
                }
            };
            let looks = |tid: i32| two.world.look(tid, &p);
            let came = if waits {
                meanwhile(&two, &Hold::at(&p, Moment::Missed), Some(two.a), &looks, &change)
            } else {
                std::thread::scope(|scope| {
                    scope.spawn(|| change(two.works_for(two.a))).join().unwrap();
                    scope.spawn(|| looks(two.works_for(two.a))).join().unwrap();
                });
                Ok(())
            };
            let seen = two.record();
            let said = came.and_then(|()| match (seen.missing(), is_link) {
                (Some(why), _) => Ok(format!("not kept: {why}")),
                (None, true) => match answer_in(&seen, &file_ask(&q)) {
                    Some(got) if *got == outside => Ok("kept, with what the link leads to".to_owned()),
                    got => Err(format!("kept, with {got:?} for the file that the link leads to: {:?}", seen.asked)),
                },
                (None, false) => match answer_in(&seen, &file_ask(&p)) {
                    Some(Got::Absent) => Err("kept, with nothing at p, as it was before the wait".to_owned()),
                    _ => Ok("kept, with p as the unit's own".to_owned()),
                },
            });
            let when = if waits { "while the look waits" } else { "before the look" };
            let what = format!("{case} {when}: {}", said.as_ref().unwrap_or_else(|why| why));
            if said.is_err() {
                bad.push(what.clone());
            }
            lines.push(what);
        }
    }
    verdict("i", &lines, &bad);
}

/// j: [`crate::name::Names`] takes a directory that was at its own text as it was for one tick of the clock, and until the next begin
/// or end of a unit. `a` looks at `d/g`, so that `d` is known, and within the same tick at `d/f`. A stranger puts another directory
/// in the place of `d`, or a link to another one: before the walk along the path, which then takes `d` as it was at the look at
/// `d/g`, or between the walk and the look. A try proves that the walk took `d` as it was kept: the look at `d/g` came to its lock
/// and that at `d/f` came to the end of its walk in the same tick, and no unit began or ended in between. A try in which the tick was
/// over shows nothing, and another one is made.
#[test]
fn another_directory_put_in_the_place_between_the_walk_and_the_look_is_not_kept_as_it_was() {
    const TRIES: usize = 60;
    let (mut lines, mut bad) = (Vec::new(), Vec::new());
    for case in ["another directory", "a link to another directory", "elsewhere"] {
        for moment in [Moment::Before, Moment::Walked, Moment::After] {
            let mut tries = 0;
            let said = loop {
                tries += 1;
                if tries > TRIES {
                    break None;
                }
                let two = Two::new();
                for (name, what) in [("d", "one"), ("e", "two"), ("new", "two"), ("x", "x")] {
                    dir(&two, name);
                    write(&two.at(&format!("{name}/f")), what);
                }
                let (d, f, g) = (two.at("d"), two.at("d/f"), two.at("d/g"));
                // A file that changed in this tick has the look wait until the tick is over.
                for name in ["d/f", "e/f", "new/f"] {
                    mem::outlast(answer::stamp(&answer::stat(&two.at(name), true).unwrap()).ctime);
                }
                let old = (file_now(f.clone()))();
                let turns = two.world.state().owned.races.now.clone();
                let passed = Mutex::new(Vec::new());
                let looks = |tid: i32| {
                    let had = passes(|| {
                        // The whole tick is for the two looks.
                        let tick = mem::tick();
                        while mem::tick() == tick {
                            std::hint::spin_loop();
                        }
                        two.world.look(tid, &g);
                        two.world.look(tid, &f);
                    });
                    *passed.lock().unwrap() = had;
                };
                let begun = turns.load(SeqCst);
                let is_same_turn = AtomicBool::new(false);
                let swap = |_: i32| {
                    is_same_turn.store(turns.load(SeqCst) == begun, SeqCst);
                    let (gone, x) = (two.root.join("gone"), two.root.join("x"));
                    match case {
                        "another directory" => {
                            std::fs::rename(answer::path(&d), &gone).unwrap();
                            std::fs::rename(two.root.join("new"), answer::path(&d)).unwrap();
                        }
                        "a link to another directory" => {
                            std::fs::rename(answer::path(&d), &gone).unwrap();
                            std::os::unix::fs::symlink("e", answer::path(&d)).unwrap();
                        }
                        _ => {
                            std::fs::rename(&x, &gone).unwrap();
                            std::fs::rename(two.root.join("new"), &x).unwrap();
                        }
                    }
                };
                let came = meanwhile(&two, &Hold::at(&f, moment), None, &looks, &swap);
                let tick_at = |path: &[u8], at: Moment| {
                    let passed = passed.lock().unwrap();
                    passed.iter().find(|(there, when, _)| there == path && *when == at).map(|(.., tick)| *tick)
                };
                let kept = tick_at(&g, Moment::Before);
                if came.is_ok() && !(is_same_turn.load(SeqCst) && kept.is_some() && kept == tick_at(&f, Moment::Walked))
                {
                    continue;
                }
                let new = (file_now(f.clone()))();
                let seen = two.record();
                break Some(came.and_then(|()| match case {
                    "elsewhere" => judge_plain(&seen, &file_ask(&f), &old),
                    _ => judge(&seen, &file_ask(&f), &old, &new),
                }));
            };
            let what = match &said {
                None => format!(
                    "{case} at {moment:?}: UNKNOWN: in none of {TRIES} tries did the walk come in the tick of the first look"
                ),
                Some(said) => format!("{case} at {moment:?}, try {tries}: {}", said.as_ref().unwrap_or_else(|why| why)),
            };
            if said.as_ref().is_some_and(Result::is_err) {
                bad.push(what.clone());
            }
            lines.push(what);
        }
    }
    verdict("j", &lines, &bad);
}

/// k: `a` writes to `ln/f`, or takes it away, while the link `ln` leads to `one`. [`World::way_with`] has worked out that the call
/// changes `one/f` and has let the lock go to ask about `ln`; meanwhile `b` turns `ln` to `two` and ends. The kernel makes the call of
/// `a` through the link as it is then, so it changes `two/f`. The change has to be noted at `two/f` and not at `one/f`, and a later
/// read of `one/f` by `a` is a question about what is outside.
#[test]
fn a_change_through_a_link_that_turned_while_its_way_was_asked_is_noted_where_it_went() {
    let (mut lines, mut bad) = (Vec::new(), Vec::new());
    for (case, removes, waits) in [
        ("a write", false, true),
        ("a removal", true, true),
        ("a write after the turn", false, false),
        ("a removal after the turn", true, false),
    ] {
        let two = Two::new();
        for (name, what) in [("one", "one"), ("two", "two")] {
            dir(&two, name);
            write(&two.at(&format!("{name}/f")), what);
        }
        link(&two, "one", "ln");
        link(&two, "two", "ln.new");
        let (path, one, other) = (two.at("ln/f"), two.at("one/f"), two.at("two/f"));
        let outside = (file_now(one.clone()))();
        let turn = turns(&two, "ln");
        let calls = |tid: i32| {
            By { world: &two.world, tid: Some(tid) }.hears(|world, tid| match removes {
                true => world.take_away(tid, &path, false),
                false => world.write(tid, &path),
            });
            // The kernel goes through the link as it is now.
            match removes {
                true => std::fs::remove_file(answer::path(&path)).unwrap(),
                false => write(&path, "written"),
            }
        };
        let change = |tid: i32| {
            turn(&By { world: &two.world, tid: Some(tid) });
            two.ends("b");
        };
        // As a control, the turn comes before the call, so that it is noted where it goes.
        let came = if waits {
            // The first way of the call is that of its note of a race ([`World::means`]); the second one is that of its change.
            meanwhile(&two, &Hold::after(1, &path, Moment::Changes), Some(two.b), &calls, &change)
        } else {
            std::thread::scope(|scope| {
                scope.spawn(|| change(two.works_for(two.b))).join().unwrap();
                scope.spawn(|| calls(two.works_for(two.a))).join().unwrap();
            });
            Ok(())
        };
        std::thread::scope(|scope| scope.spawn(|| two.world.look(two.works_for(two.a), &one)).join().unwrap());
        let is_own = |name: &[u8]| {
            let state = two.world.state();
            let at = Place { name: name.to_vec(), by: Vec::new() };
            matches!(state.owner(&at, FILE, two.a), Owner::Own)
        };
        let (at_other, at_one) = (is_own(&other), is_own(&one));
        let seen = two.record();
        let read = answer_in(&seen, &file_ask(&one));
        let said = came.and_then(|()| {
            let what = format!(
                "noted at two/f: {at_other}, at one/f: {at_one}; the later read of one/f: {}",
                if read == Some(&outside) { "a question" } else { "no question" }
            );
            if at_other && !at_one && read == Some(&outside) { Ok(what) } else { Err(what) }
        });
        let what = format!("{case}: {}", said.as_ref().unwrap_or_else(|why| why));
        if said.is_err() {
            bad.push(what.clone());
        }
        lines.push(what);
    }
    verdict("k", &lines, &bad);
}

mod search;
