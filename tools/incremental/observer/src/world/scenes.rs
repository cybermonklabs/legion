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
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Stage {
    Waits,
    Stands,
    Goes,
}

type Holds = Vec<(Vec<u8>, Moment, Stage)>;

/// The looks that the scenes hold up, by the path and the moment. Each scene has paths of its own.
static HOLDS: Mutex<Holds> = Mutex::new(Vec::new());
/// Says each change of [`HOLDS`], and that a look is over.
static TURNED: Condvar = Condvar::new();

fn holds() -> MutexGuard<'static, Holds> {
    HOLDS.lock().unwrap_or_else(|held| held.into_inner())
}

fn stage_of(all: &Holds, path: &[u8], moment: Moment) -> Option<Stage> {
    all.iter().find(|(at, when, _)| at == path && *when == moment).map(|(.., stage)| *stage)
}

/// Holds up a look at this path at this moment, where a scene waits for one there, until the scene lets it go. Only the first
/// look that comes there stands.
pub fn stand(path: &[u8], moment: Moment) {
    let mut all = holds();
    if stage_of(&all, path, moment) != Some(Stage::Waits) {
        return;
    }
    set(&mut all, path, moment, Stage::Stands);
    TURNED.notify_all();
    while stage_of(&all, path, moment) == Some(Stage::Stands) {
        all = TURNED.wait(all).unwrap_or_else(|held| held.into_inner());
    }
}

fn set(all: &mut Holds, path: &[u8], moment: Moment, stage: Stage) {
    for one in all.iter_mut().filter(|(at, when, _)| at == path && *when == moment) {
        one.2 = stage;
    }
}

/// How long a scene waits for what has to come at once, so that a fault ends it and does not hang it.
const LIMIT: Duration = Duration::from_secs(20);

/// A look that a scene holds up.
struct Hold {
    path: Vec<u8>,
    moment: Moment,
    /// Whether the look is over, wherever it went.
    is_over: AtomicBool,
}

impl Hold {
    fn at(path: &[u8], moment: Moment) -> Self {
        holds().push((path.to_vec(), moment, Stage::Waits));
        Self { path: path.to_vec(), moment, is_over: AtomicBool::new(false) }
    }

    fn stage(&self, all: &Holds) -> Option<Stage> {
        stage_of(all, &self.path, self.moment)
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
        set(&mut holds(), &self.path, self.moment, Stage::Goes);
        TURNED.notify_all();
    }
}

impl Drop for Hold {
    fn drop(&mut self) {
        // A look that still stands goes on.
        holds().retain(|(at, when, _)| !(*at == self.path && *when == self.moment));
        TURNED.notify_all();
    }
}

thread_local! {
    /// Whether the looks of this thread have the planted fault.
    static EARLY: Cell<bool> = const { Cell::new(false) };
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

/// One case of a scene, made for one world.
struct Prepared {
    case: String,
    ask: Ask,
    look: Box<dyn Fn(&World, i32) + Sync>,
    now: Box<dyn Fn() -> Got + Sync>,
    change: Box<dyn Fn(&By) + Sync>,
    stands: Vec<(Vec<u8>, Moment)>,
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

/// g: a unit beside `a` has the file open for writing, or mapped, when `a` looks, and writes to it with no call that names it.
#[test]
fn a_file_that_a_unit_beside_has_open_or_mapped_and_writes_while_its_look_stood_is_not_kept_as_it_was() {
    use std::os::unix::fs::FileExt;
    // Whoever writes opens the file before the look: a unit of the work, with a call that the recorder hears, or a stranger.
    let opens = |two: &Two, case: &str, mapped: bool| {
        let f = two.at("f");
        write(&f, "one");
        let file = std::fs::File::options().read(true).write(true).open(answer::path(&f)).unwrap();
        let tid = two.works_for(two.b);
        By { world: &two.world, tid: Some(tid) }.hears(|world, tid| world.open(tid, &f, O_RDWR));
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
        looks_at_file(case, f, change, &ALL)
    };
    file_scene("g", &[&|two| opens(two, "open for writing", false), &|two| opens(two, "mapped", true)]);
}
