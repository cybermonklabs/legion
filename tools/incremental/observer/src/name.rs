//! The one name of a place, whatever path leads there.
//!
//! A place is an entry of a directory. `..`, a link on the way and a second mount give it more paths than one, and what the
//! work does by one of them it does to all. So whatever is kept about who changed a place, and whatever is closed by a change,
//! goes by this name, and only the question in the record has the path that the work used.
//!
//! The kernel says which directory it is, by its device and its inode, at the moment of the call. Such a number says nothing of
//! what is below what, so each has one text: the real path under which it was seen first. That is only good while the same
//! directory is there, so somebody has to look.
//!
//! A directory that is at its own text has no link on its way, and that stays so until somebody takes a directory away there,
//! moves something or makes a link. The work does none of that unseen, but what is outside the work can, as the client does
//! between two units. So a unit that asks looks at such a directory once, unless another one did since this one began, and once more
//! when it ends. Whoever changes something looks at it in each tick of the clock.
//! If it is another one then, by its number, and no call of the work was to turn it, a stranger did that.
//!
//! One that is the same again by then can have been away, with another one in its place. Its two times say that: to move a directory
//! changes the time of the last change and leaves that of the last write. So each directory on the way, and each above it, is looked
//! at when a unit first comes there and once more when the unit ends.
//!
//! An overlay does the same to a directory where the first write below it from below copies an entry of it into the layer on top: it puts
//! back the time of the last write (`ovl_do_copy_up` in `fs/overlayfs/copy_up.c`, the same from Linux 6.6 to 7.0). A move also takes the
//! name from the directory above for a while, which moves the time of a change there too. So where that one has an older time, the
//! directory was not moved, and [`How::PutBack`] leaves it to [`crate::own::Owned`] to say whether the work itself wrote there.

use crate::answer::{self, Directory};
use crate::fast::{Map, Set};
use crate::mem;
use crate::own::{below, join, split, ups};
use libc::*;

/// Where a path leads.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash)]
pub struct Place {
    /// Its one name.
    pub name: Vec<u8>,
    /// What else has to stay as it is for the path to lead there: each link on the way, each directory that `..` leaves, and
    /// what is missing where the path goes on. By their one names too.
    pub by: Vec<Vec<u8>>,
}

/// The device and the inode of a directory.
type Number = (u64, u64);

/// How many units began or ended until now, and the time by the clock that goes on in ticks.
type Now = (usize, (i64, i64));

/// A directory that was at its own text, and the last look that found it there.
struct Kept {
    number: Number,
    /// When it was made, or nothing where the file system does not say it. A new one can get the number of one that is gone.
    born: (i64, u32),
    at: Now,
}

/// A stranger took a directory away or put another one in its place, or did so and put it back.
#[derive(Debug, PartialEq, Eq)]
pub struct Swapped {
    pub dir: Vec<u8>,
    /// How many units had begun or ended at the last look that found it as it was.
    pub seen: usize,
    pub how: How,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum How {
    /// It is another one, or none.
    Another,
    /// Only the time at which it was made is another one. On an overlay that is also so where the work is the first to write into
    /// a directory from below.
    Younger,
    /// It is the same one, and was away meanwhile or got other rights or another time.
    Back,
    /// The same as [`How::Back`] on an overlay, where nothing was moved away from the directory above it since the look before, at
    /// this tick of the clock of the files ([`mem::file_tick`]). A first write below it from below gives it that too.
    PutBack((i64, i64)),
}

impl Place {
    /// Whether a link in `/proc` is on the way.
    pub fn goes_by_proc(&self) -> bool {
        self.by.iter().any(|at| at.starts_with(b"/proc/"))
    }
}

/// The one text of each directory that was seen.
#[derive(Default)]
pub struct Names {
    dirs: Map<Number, Vec<u8>>,
    now: Now,
    /// Those that are at their own text.
    plain: Map<Vec<u8>, Kept>,
    /// Each directory at its own text as it was at the last look, how many units had begun or ended then, and the tick of the clock of
    /// the files right before that look.
    seen: Map<Vec<u8>, (Directory, usize, (i64, i64))>,
    /// Those to which the work gave other rights or another time, so that their times say nothing.
    stamped: Set<Vec<u8>>,
    /// How many units had begun or ended when the unit began that asks now.
    since: usize,
    /// Whether a look at a directory is good for as long as that unit runs, and not only for this tick.
    is_for_unit: bool,
    pub swapped: Vec<Swapped>,
    /// Where a call was to change that, and whether a link can be there since. The recorder sees a call before the kernel makes
    /// it, so what a look finds there can be what was there before, and no such place is ever among the others again.
    turned: Map<Vec<u8>, bool>,
}

/// What a look found, or its error.
pub type There = Result<stat64, i32>;

/// What a call can do to the directory at a name.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Turn {
    /// It takes it away, if nothing is in it.
    Goes,
    /// It puts something there that can be a link.
    Link,
    /// It gives another name to it and to all below it, and something else can come there.
    Moves,
}

/// As many links as the kernel follows in one path.
const LINKS: usize = 40;

impl Names {
    /// Says how many units began or ended until now, before anybody asks.
    pub fn at(&mut self, now: usize) -> &mut Self {
        self.now = (now, mem::tick());
        self
    }

    /// Whoever asks belongs to a unit that began when so many had begun or ended. It gets the place that a path had at its first question
    /// about a directory. Where a stranger puts another one there or moves this one, the look when the unit ends says so.
    pub fn for_unit(&mut self, since: Option<usize>) -> &mut Self {
        self.is_for_unit = since.is_some();
        self.since = since.unwrap_or(self.since);
        self
    }

    /// The place to which a path leads. `follow` says whether a link at its end is followed.
    pub fn place(&mut self, path: &[u8], follow: bool) -> Place {
        self.place_with(path, follow, None).0
    }

    /// The same, and what is at the path itself, where that took a look. So who asks for that next needs no other one. `there` is what
    /// somebody found at the path already.
    pub fn place_with(&mut self, path: &[u8], follow: bool, there: Option<There>) -> (Place, Option<There>) {
        let mut found = there;
        // Nearly every path has no link on its way. Then the closest directory that is there says so by its text.
        if !path.split(|byte| *byte == b'/').any(|name| name == b"..") {
            let (mut up, mut rest) = (split(path).0, path);
            let is_plain = loop {
                match self.dir(up) {
                    Some((_, is_plain)) => break is_plain,
                    None if up == b"/" => break true, // nobody gets there
                    None => (up, rest) = (split(up).0, up),
                }
            };
            let goes_on = follow || rest.len() < path.len();
            let mut is_link = || {
                let is_whole = rest.len() == path.len();
                let there = found.filter(|_| is_whole).unwrap_or_else(|| answer::stat(rest, false));
                if is_whole {
                    found = Some(there);
                }
                there.is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK)
            };
            if is_plain && !(goes_on && is_link()) {
                // Where a directory on the way is missing, or no directory, what is made there makes another answer below.
                let by = if rest.len() < path.len() { vec![rest.to_vec()] } else { Vec::new() };
                return (Place { name: path.to_vec(), by }, found);
            }
        }
        (self.walk(path, follow), found)
    }

    /// The same, name by name as the kernel does it.
    fn walk(&mut self, path: &[u8], follow: bool) -> Place {
        let names = |path: &[u8]| -> Vec<Vec<u8>> {
            let names = path.split(|byte| *byte == b'/').filter(|name| !name.is_empty() && *name != b".");
            names.rev().map(<[u8]>::to_vec).collect()
        };
        let (mut at, mut rest, mut by, mut links) = (b"/".to_vec(), names(path), Vec::new(), 0);
        while let Some(name) = rest.pop() {
            if name == b".." {
                by.push(at.clone());
                at = split(&at).0.to_vec(); // no link is in it, so this is what the kernel does
                continue;
            }
            let next = join(&at, &name);
            if rest.is_empty() && !follow {
                at = next;
                break;
            }
            if self.is_known(&next) {
                at = next;
                continue;
            }
            match answer::stat(&next, false).map(|there| there.st_mode & S_IFMT) {
                Ok(S_IFLNK) if links < LINKS => {
                    links += 1;
                    let to = mem::link_text(&next).unwrap_or_default();
                    if to.starts_with(b"/") {
                        at = b"/".to_vec();
                    }
                    rest.extend(names(&to));
                    by.push(next);
                }
                Ok(S_IFDIR) => {
                    self.dir(&next); // the next path finds it known
                    at = next;
                }
                _ if rest.is_empty() => at = next,
                // Nothing leads on from here.
                _ => {
                    by.push(next.clone());
                    at = next;
                    while let Some(name) = rest.pop() {
                        at = join(&at, &name);
                    }
                }
            }
        }
        let mut text = |path: Vec<u8>| self.text(&path);
        Place { name: text(at), by: by.into_iter().map(text).collect() }
    }

    /// The one name of a path without a link on its way.
    fn text(&mut self, path: &[u8]) -> Vec<u8> {
        if path == b"/" {
            return path.to_vec();
        }
        let (dir, name) = split(path);
        let dir = self.dir(dir).map_or_else(|| self.text(dir), |(text, _)| text);
        join(&dir, name)
    }

    /// The call can turn what is at this name.
    pub fn turns(&mut self, name: &[u8], turn: Turn) {
        *self.turned.entry(name.to_vec()).or_default() |= turn != Turn::Goes;
        self.plain.remove(name);
        self.seen.remove(name);
        if turn == Turn::Moves {
            self.plain.retain(|dir, _| !below(dir, name));
            self.seen.retain(|dir, _| !below(dir, name));
        }
    }

    /// The call gives the directory at this name other rights or another time.
    pub fn stamps(&mut self, dir: &[u8]) {
        self.look_again(dir);
        self.stamped.insert(dir.to_vec());
    }

    /// The one text of a directory that is there, and whether this is its path without a link on the way.
    pub fn dir(&mut self, dir: &[u8]) -> Option<(Vec<u8>, bool)> {
        if self.is_known(dir) {
            return Some((dir.to_vec(), true));
        }
        let found = self.look_at(dir);
        if found.as_ref().is_some_and(|(_, is_plain)| *is_plain) {
            // Where one was looked at since the unit began, all above it were.
            for up in ups(dir).skip(1) {
                if self.seen.get(up).is_some_and(|(_, at, _)| *at >= self.since) {
                    break;
                }
                self.look_at(up);
            }
        }
        found
    }

    /// Whether a directory is at its own text by a look that is still good.
    fn is_known(&self, dir: &[u8]) -> bool {
        self.plain.get(dir).is_some_and(|had| had.at == self.now || self.is_for_unit && had.at.0 >= self.since)
    }

    /// Whether the way to a directory goes through a link by now, though it is at its own text: where it was moved, and a link
    /// to it was put in its place, or in the place of one above it.
    fn is_by_link(&self, dir: &[u8]) -> bool {
        ups(dir).any(|up| self.turned.get(up) == Some(&true)) && mem::realpath(dir).as_deref() != Some(dir)
    }

    /// Looks at a directory that was at its own text the last time, whenever that was.
    pub fn look_again(&mut self, dir: &[u8]) {
        if self.plain.contains_key(dir) || self.seen.contains_key(dir) {
            self.look_at(dir);
        }
    }

    fn look_at(&mut self, dir: &[u8]) -> Option<(Vec<u8>, bool)> {
        // Whatever changes after it gets this time or a later one.
        let tick = mem::file_tick();
        let there = answer::directory(dir);
        #[cfg(test)]
        let there = tests::NEXT_LOOK.take().or(there);
        let text = there.and_then(|there| self.text_of(dir, there.number));
        let now = there.filter(|_| text.as_deref() == Some(dir) && !self.is_by_link(dir));
        if let Some(had) = self.plain.remove(dir)
            && now.map(|now| (now.number, now.born)) != Some((had.number, had.born))
        {
            let how = if now.is_some_and(|now| now.number == had.number) { How::Younger } else { How::Another };
            self.swapped.push(Swapped { dir: dir.to_vec(), seen: had.at.0, how });
        }
        // The kernel changes what is below `/proc` itself.
        if let Some(now) = now.filter(|_| !answer::is_made_up(dir)) {
            if let Some((was, seen, looked)) = self.seen.insert(dir.to_vec(), (now, self.now.0, tick))
                && now.was_away_since(&was)
                && !self.stamped.contains(dir)
                && !is_in_between(dir, &now, tick)
            {
                let how = if is_put_back(dir, &now, &was, looked) { How::PutBack(looked) } else { How::Back };
                self.swapped.push(Swapped { dir: dir.to_vec(), seen, how });
            }
            if !ups(dir).any(|up| self.turned.contains_key(up)) {
                self.plain.insert(dir.to_vec(), Kept { number: now.number, born: now.born, at: self.now });
            }
        }
        text.map(|text| (text, now.is_some()))
    }

    /// The one text of the directory with this number, which is at `dir`.
    fn text_of(&mut self, dir: &[u8], number: Number) -> Option<Vec<u8>> {
        if let Some(text) = self.dirs.get(&number)
            && (text == dir || answer::directory(text).is_some_and(|it| it.number == number))
        {
            return Some(text.clone());
        }
        let real = mem::realpath(dir)?;
        let text = if real == b"/" { real } else { self.text(&real) };
        self.dirs.insert(number, text.clone());
        Some(text)
    }
}

/// Whether what this look, begun at the `tick`, found of a directory was the middle of a change that the next look tells from a stranger's move
/// there and back. The kernel sets the two times one after the other where a name comes there or goes, and it gives them one after the other
/// too. So the look can have the new time of the change and the old one of the write, as after a move, and the next one has both, or those of
/// a change that came after it ([`Directory::is_in_the_middle_of`]). And where it moves the directory itself, the time comes before the new
/// name. So the next look finds it no more. If it is there again later, that move gave it another time once more, and the look after that
/// says so.
fn is_in_between(dir: &[u8], found: &Directory, tick: (i64, i64)) -> bool {
    let is_its = |now: Option<Directory>| {
        now.is_none_or(|now| now.number != found.number || found.is_in_the_middle_of(&now, tick))
    };
    // Most often the change is over by now. Where many make names there, its time is there only until the next one comes.
    if let Some(now) = (0..3).map(|_| answer::directory(dir)).find(|now| now.as_ref() != Some(found)) {
        return is_its(now);
    }
    // Who makes the change can lose the processor in between, for longer than anybody wants to wait and look. But it holds the directory's
    // lock for both times, and where it moves the directory, the lock of the one above until the name is the new one. A listing waits for it.
    #[cfg(test)]
    tests::BEFORE_THE_LOCK.take().into_iter().for_each(|does| does());
    for at in [split(dir).0, dir] {
        let _ = answer::has_any(at);
    }
    is_its(answer::directory(dir))
}

/// Whether what a look found of a directory since it `was` so, at the tick `looked`, can be an overlay's first write below it from
/// below, and no move. The overlay makes the entry in the layer on top, and puts back the time of the last write of the directory
/// (`ovl_set_timestamps` with `ATTR_CTIME`), so only its time of a change moves. A move of the directory gives it that too, and takes its
/// name from the one above for a while, which gives that one a later time of a change.
fn is_put_back(dir: &[u8], now: &Directory, was: &Directory, looked: (i64, i64)) -> bool {
    let is_layered = mem::is_layered(dir);
    #[cfg(test)]
    let is_layered = is_layered || tests::LAYERED.get();
    let up = split(dir).0;
    dir != b"/"
        && now.has_the_names_of(was)
        && is_layered
        && answer::directory(up).is_some_and(|up| !up.can_have_changed_since(looked))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::ffi::OsStrExt;
    use std::os::unix::fs::symlink;
    use std::path::{Path, PathBuf};
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering::SeqCst};
    use std::time::Duration;

    std::thread_local! {
        /// What the next look of this thread at a directory finds, in place of what is there.
        pub static NEXT_LOOK: std::cell::Cell<Option<answer::Directory>> = const { std::cell::Cell::new(None) };
        /// What happens right before this thread waits for the lock of a directory.
        pub static BEFORE_THE_LOCK: std::cell::Cell<Option<Box<dyn FnOnce()>>> = const { std::cell::Cell::new(None) };
        /// Whether this thread takes each file system for an overlay.
        pub static LAYERED: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    }

    fn ready(name: &str) -> PathBuf {
        let at = std::env::temp_dir().join(format!("observer-name-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&at);
        std::fs::create_dir_all(at.join("a/b")).expect("the directories");
        std::fs::create_dir_all(at.join("real/sub")).expect("the directories");
        for (to, link) in [("real", "l"), ("l", "ll"), ("gone/on", "dead"), ("../real/f", "a/f"), ("round", "round")] {
            symlink(to, at.join(link)).expect("a link");
        }
        std::fs::write(at.join("real/f"), "f").expect("a file");
        std::fs::canonicalize(at).expect("its real path")
    }

    fn bytes(path: &Path) -> &[u8] {
        path.as_os_str().as_bytes()
    }

    #[test]
    fn each_path_to_a_place_gives_its_one_name() {
        let at = ready("one");
        let mut names = Names::default();
        // The path, whether a link at its end is followed, the name, and by what it leads there.
        type Case<'a> = (&'a str, bool, &'a str, &'a [&'a str]);
        let cases: &[Case] = &[
            ("real/f", true, "real/f", &[]),
            ("real/new", true, "real/new", &[]),
            ("l/f", true, "real/f", &["l"]),
            ("l/new", false, "real/new", &["l"]),
            ("ll/sub/new", true, "real/sub/new", &["ll", "l"]),
            ("l", false, "l", &[]),
            ("l", true, "real", &["l"]),
            ("a/../real/f", true, "real/f", &["a"]),
            ("ll/../a/b", true, "a/b", &["ll", "l", "real"]),
            ("a/f", true, "real/f", &["a/f", "a"]),
            ("a/f", false, "a/f", &[]),
            ("real/none/x/y", true, "real/none/x/y", &["real/none"]),
            ("l/none/x", true, "real/none/x", &["l", "real/none"]),
            ("a/none/../b", true, "a/none/../b", &["a/none"]),
            ("dead/x", true, "gone/on/x", &["dead", "gone"]),
            ("dead", true, "gone/on", &["dead", "gone"]),
            ("real/f/x", true, "real/f/x", &["real/f"]),
        ];
        for (path, follow, name, by) in cases {
            let place = names.place(bytes(&at.join(path)), *follow);
            let want = Place {
                name: bytes(&at.join(name)).to_vec(),
                by: by.iter().map(|path| bytes(&at.join(path)).to_vec()).collect(),
            };
            assert_eq!(place, want, "{path}");
        }
        // A link to itself leads nowhere, and that has to come to an end.
        assert_eq!(names.place(bytes(&at.join("round")), true).name, bytes(&at.join("round")));
        std::fs::remove_dir_all(at).expect("it goes");
    }

    #[test]
    fn a_directory_that_was_moved_or_replaced_gets_its_new_name() {
        let at = ready("moved");
        let mut names = Names::default();
        // A unit begins or ends before each look, so what somebody did outside the work is seen.
        let mut now = 0;
        let mut name = |path: &str| {
            now += 1;
            names.at(now).place(bytes(&at.join(path)), true).name
        };
        assert_eq!(name("real/sub/x"), bytes(&at.join("real/sub/x")));
        std::fs::rename(at.join("real"), at.join("other")).expect("it moves");
        assert_eq!(name("other/sub/x"), bytes(&at.join("other/sub/x")));
        assert_eq!(name("real/sub/x"), bytes(&at.join("real/sub/x")));
        symlink("other", at.join("real")).expect("a link in its place");
        assert_eq!(name("real/sub/x"), bytes(&at.join("other/sub/x")));
        std::fs::remove_file(at.join("real")).expect("it goes");
        std::fs::create_dir_all(at.join("real/sub")).expect("another one");
        assert_eq!(name("real/sub/x"), bytes(&at.join("real/sub/x")));
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// The recorder says that a call can turn a place before the kernel makes the call, and other threads look in between.
    #[test]
    fn a_place_that_a_call_was_to_turn_is_looked_at_each_time() {
        let at = ready("turned");
        let mut names = Names::default();
        let (real, sub) = (at.join("real"), at.join("real/sub"));
        let name = |names: &mut Names, path: &str| names.place(bytes(&at.join(path)), true);
        let is_missing = |place: Place| place.by == [bytes(&sub)];
        assert!(name(&mut names, "real/sub/x").by.is_empty());
        // No tick goes by here, so only what the recorder was told has it look again.
        names.turns(bytes(&sub), Turn::Goes);
        assert!(name(&mut names, "real/sub/x").by.is_empty(), "it is there until the kernel makes the call");
        std::fs::remove_dir(&sub).expect("it goes");
        assert!(is_missing(name(&mut names, "real/sub/x")));
        // The same for all below a directory that is moved. It keeps its text while a link in its old place leads there, but that
        // link is on the way then.
        assert!(name(&mut names, "a/b/x").by.is_empty());
        names.turns(bytes(&at.join("a")), Turn::Moves);
        assert!(name(&mut names, "a/b/x").by.is_empty(), "nothing was moved yet");
        std::fs::rename(at.join("a"), real.join("a")).expect("it moves");
        names.turns(bytes(&at.join("a")), Turn::Link);
        symlink("real/a", at.join("a")).expect("a link in its place");
        let place = name(&mut names, "a/b/x");
        assert_eq!(place.name, name(&mut names, "real/a/b/x").name);
        assert_eq!(place.by, [bytes(&at.join("a"))]);
        assert_eq!(names.swapped, [], "no stranger did any of this");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    #[test]
    fn what_a_stranger_did_to_a_directory_is_said_once() {
        let at = ready("kept");
        let sub = at.join("real/sub");
        let mut names = Names::default();
        let mut looks = |now: usize| {
            let place = names.at(now).place(bytes(&sub.join("x")), true);
            (place.by.is_empty(), std::mem::take(&mut names.swapped))
        };
        let swapped = |seen, how| vec![Swapped { dir: bytes(&sub).to_vec(), seen, how }];
        assert_eq!(looks(1), (true, vec![]));
        assert_eq!(looks(2), (true, vec![]));
        std::fs::rename(&sub, at.join("old")).expect("it moves");
        std::fs::create_dir(&sub).expect("another one");
        assert_eq!(looks(3), (true, swapped(2, How::Another)));
        assert_eq!(looks(4), (true, vec![]));
        std::fs::remove_dir(&sub).expect("it goes");
        assert_eq!(looks(5), (false, swapped(4, How::Another)));
        assert_eq!(looks(6), (false, vec![]));
        // A new one can get the number of the one that is gone, and then only the time at which it was made tells them apart.
        // Whatever runs beside this can take that number first.
        std::fs::create_dir(&sub).expect("one more");
        assert_eq!(looks(7), (true, vec![]));
        let number = || answer::directory(bytes(&sub)).expect("it is there").number;
        let (mut now, mut is_same) = (7, false);
        while !is_same && now < 207 {
            std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
            let had = number();
            std::fs::remove_dir(&sub).expect("it goes");
            std::fs::create_dir(&sub).expect("one more");
            is_same = number() == had;
            now += 1;
            assert_eq!(looks(now), (true, swapped(now - 1, if is_same { How::Younger } else { How::Another })));
        }
        assert!(is_same, "no new directory got the number of the one that was gone, so this shows nothing");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// A look before and one after are enough, at the directory and at each one above it. What comes into a directory or goes is no
    /// move of it, also where that is the last that was done there.
    #[test]
    fn a_directory_that_a_stranger_moved_for_a_while_is_known_by_its_times() {
        use std::fs::{Permissions, create_dir, remove_file, rename, set_permissions, write};
        use std::os::unix::fs::PermissionsExt;
        let at = ready("back");
        let (real, sub, old) = (at.join("real"), at.join("real/sub"), at.join("old"));
        let away = |dir: &std::path::Path| {
            rename(dir, &old).and_then(|()| rename(&old, dir)).expect("it moves and comes back")
        };
        let mut names = Names::default();
        let mut now = 0;
        let mut looks = |does: &dyn Fn()| {
            let look = |names: &mut Names| [&sub, &real, &at].into_iter().for_each(|dir| names.look_again(bytes(dir)));
            now += 1;
            names.since = now;
            names.at(now).place(bytes(&sub.join("x")), true);
            look(&mut names);
            names.swapped.clear();
            std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
            does();
            look(names.at(now));
            std::mem::take(&mut names.swapped).into_iter().map(|one| (one.dir, one.how)).collect::<Vec<_>>()
        };
        let back = |dir: &std::path::Path| vec![(bytes(dir).to_vec(), How::Back)];
        assert_eq!(looks(&|| ()), [], "with nothing done");
        assert_eq!(looks(&|| away(&sub)), back(&sub));
        assert_eq!(looks(&|| away(&real)), back(&real), "the one above");
        assert_eq!(looks(&|| write(sub.join("y"), "").expect("a file")), [], "a new name in it");
        assert_eq!(looks(&|| remove_file(sub.join("y")).expect("it goes")), [], "a name that goes");
        assert_eq!(looks(&|| create_dir(sub.join("s")).expect("a directory")), []);
        let both = || {
            write(sub.join("y"), "").expect("a file");
            std::thread::sleep(std::time::Duration::from_millis(15));
            away(&sub);
        };
        assert_eq!(looks(&both), back(&sub), "a new name, and then it was away");
        // Nobody can tell these from a move.
        let mode = || set_permissions(&sub, Permissions::from_mode(0o700)).expect("other rights");
        assert_eq!(looks(&mode), back(&sub));
        names.stamps(bytes(&sub));
        mode();
        names.look_again(bytes(&sub));
        assert_eq!(names.swapped, [], "the work gave it other rights itself");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// An overlay puts back the time of the last write of a directory where the first write below it from below copies an entry of it
    /// into the layer on top (`ovl_do_copy_up` in `fs/overlayfs/copy_up.c`). So only its time of a change moves, as with a move. Here
    /// the test does that itself, and the recorder takes the file system for an overlay. Where a name went from the directory above
    /// and came back meanwhile, the directory was moved too.
    #[test]
    fn a_directory_whose_time_an_overlay_put_back_was_not_moved_where_the_one_above_kept_its_names() {
        use std::fs::{File, create_dir, rename};
        let at = ready("put-back");
        // The first look comes in a later tick than the names in the directory above, or that one can have changed since.
        std::thread::sleep(std::time::Duration::from_millis(15));
        let (sub, old) = (at.join("real/sub"), at.join("old"));
        let put_back = || {
            let written = std::fs::metadata(&sub).and_then(|there| there.modified()).expect("its time");
            create_dir(sub.join(format!("up{}", mem::file_tick().1))).expect("the entry on top");
            File::open(&sub).and_then(|dir| dir.set_modified(written)).expect("its time back");
        };
        let away = || rename(&sub, &old).and_then(|()| rename(&old, &sub)).expect("it moves and comes back");
        let mut names = Names::default();
        let mut now = 0;
        let mut looks = |does: &dyn Fn(), is_layered: bool| {
            let look = |names: &mut Names| {
                [&sub, &at.join("real"), &at].into_iter().for_each(|dir| names.look_again(bytes(dir)))
            };
            now += 1;
            names.since = now;
            names.at(now).place(bytes(&sub.join("x")), true);
            look(&mut names);
            names.swapped.clear();
            std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
            does();
            LAYERED.set(is_layered);
            look(names.at(now));
            LAYERED.set(false);
            let how = |how| if matches!(how, How::PutBack(_)) { "put back" } else { "back" };
            std::mem::take(&mut names.swapped).into_iter().map(|one| (one.dir, how(one.how))).collect::<Vec<_>>()
        };
        let said = |how| vec![(bytes(&sub).to_vec(), how)];
        assert_eq!(looks(&put_back, true), said("put back"));
        assert_eq!(looks(&put_back, false), said("back"), "on another file system");
        assert_eq!(looks(&|| (put_back(), away()).1, true), said("back"), "put back, and then it was away");
        assert_eq!(looks(&|| (away(), put_back()).1, true), said("back"), "it was away, and then put back");
        assert_eq!(looks(&away, true), said("back"), "only away");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// A look that comes between the two times of one change finds what a move would leave. The next look tells them apart. Where the change is
    /// over by then, nobody waits for the directory's lock: whoever makes the next name can have it first, and nobody can tell a move from two
    /// changes.
    #[test]
    fn a_look_in_the_middle_of_a_change_is_made_again() {
        let at = ready("middle");
        let mut names = Names::default();
        names.dir(bytes(&at));
        let was = answer::directory(bytes(&at)).expect("a directory");
        std::thread::sleep(Duration::from_millis(15));
        std::fs::write(at.join("one"), "").expect("a name comes");
        let middle = answer::directory(bytes(&at)).expect("a directory").in_the_middle_since(&was);
        assert!(middle.was_away_since(&was), "alone it looks like a move");
        NEXT_LOOK.set(Some(middle));
        let next = at.join("two");
        BEFORE_THE_LOCK.set(Some(Box::new(move || {
            std::thread::sleep(Duration::from_millis(15));
            std::fs::write(next, "").expect("the next name comes");
        })));
        names.look_again(bytes(&at));
        assert_eq!(NEXT_LOOK.take(), None, "the look found it");
        assert_eq!(names.swapped, []);
        assert!(BEFORE_THE_LOCK.take().is_some(), "it waited for the lock");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// The kernel gives a directory that it moves the time of that before the new name. A look in between says nothing of a stranger, whoever
    /// moves it. Where it comes back, the next look says that it was away.
    #[test]
    fn a_look_in_the_middle_of_a_move_does_not_say_that_it_is_back() {
        let at = ready("moving");
        let (sub, other) = (at.join("real/sub"), at.join("real/other"));
        let mut names = Names::default();
        names.dir(bytes(&sub));
        let was = answer::directory(bytes(&sub)).expect("a directory");
        std::thread::sleep(Duration::from_millis(15));
        std::fs::rename(&sub, &other).expect("it moves");
        let middle = answer::directory(bytes(&other)).expect("a directory");
        assert!(middle.was_away_since(&was), "alone it looks like one that is back");
        NEXT_LOOK.set(Some(middle));
        names.look_again(bytes(&sub));
        assert_eq!(NEXT_LOOK.take(), None, "the look found it");
        assert_eq!(names.swapped, []);
        std::thread::sleep(Duration::from_millis(15));
        std::fs::rename(&other, &sub).expect("it comes back");
        names.look_again(bytes(&sub));
        assert_eq!(names.swapped.iter().map(|one| one.how).collect::<Vec<_>>(), [How::Back]);
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// A stranger moved the directory away and back before the look began, and names come there after the look. The look finds the time of
    /// the move and the old time of the write, and the next one only a name that came later. That stays a move, whatever came after it.
    #[test]
    fn a_move_before_the_look_stays_one_though_names_come_after_it() {
        let at = ready("moved-before");
        let (sub, old) = (at.join("real/sub"), at.join("old"));
        let mut names = Names::default();
        names.dir(bytes(&sub));
        std::thread::sleep(Duration::from_millis(15));
        std::fs::rename(&sub, &old).and_then(|()| std::fs::rename(&old, &sub)).expect("it moves and comes back");
        std::thread::sleep(Duration::from_millis(15)); // the look begins in a later tick of the clock
        let next = sub.join("new");
        BEFORE_THE_LOCK.set(Some(Box::new(move || std::fs::write(next, "").expect("a name comes"))));
        names.look_again(bytes(&sub));
        assert!(BEFORE_THE_LOCK.take().is_none(), "it did not wait for the lock");
        assert_eq!(names.swapped.iter().map(|one| one.how).collect::<Vec<_>>(), [How::Back]);
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// Where names come on, the look after one in the middle of a change can have the write of a later change. That counts as the middle of
    /// the change that the look found where that came after the look began, and not where it came before. Here a write ahead of the clock
    /// stands for the later change, and the look finds the time of a change ahead of it or behind it.
    #[test]
    fn a_change_during_the_look_is_its_middle_though_more_names_came() {
        let looks = |name: &str, seconds: i64| {
            let at = ready(name);
            let mut names = Names::default();
            names.dir(bytes(&at));
            let was = answer::directory(bytes(&at)).expect("a directory");
            std::thread::sleep(Duration::from_millis(15));
            let later = std::time::SystemTime::now() + Duration::from_secs(10);
            std::fs::File::open(&at).and_then(|dir| dir.set_modified(later)).expect("its time");
            std::thread::sleep(Duration::from_millis(15)); // the look begins in a later tick of the clock
            let (now, nanos) = mem::file_tick();
            let middle = was.changed_at((now + seconds, nanos as u32));
            assert!(middle.was_away_since(&was), "alone it looks like a move");
            NEXT_LOOK.set(Some(middle));
            names.look_again(bytes(&at));
            assert_eq!(NEXT_LOOK.take(), None, "the look found it");
            std::fs::remove_dir_all(at).expect("it goes");
            names.swapped.len()
        };
        assert_eq!(looks("during", 5), 0, "a change after the look began");
        assert_eq!(looks("before", -1), 1, "a change before the look began");
    }

    /// Others make names in a directory and take them away all the time, as all do in the one for temporary files. Nobody moves it, and no
    /// look says so, also none in the middle of such a change. Where a change began before the look and a second one comes before the next
    /// look, nobody can tell a move from that. So each change waits for a look that began after the one before, and then a little, each time
    /// another while.
    #[test]
    fn a_directory_in_which_names_come_and_go_was_not_away() {
        let at = ready("busy");
        let (is_over, looks) = (AtomicBool::new(false), AtomicUsize::new(0));
        let mut names = Names::default();
        std::thread::scope(|threads| {
            threads.spawn(|| {
                let one = at.join("one");
                let mut turn = 0;
                let mut waits = || {
                    let had = looks.load(SeqCst);
                    while looks.load(SeqCst) < had + 2 && !is_over.load(SeqCst) {
                        std::thread::yield_now();
                    }
                    turn = (turn + 7) % 500;
                    (0..turn).for_each(|_| std::hint::spin_loop());
                };
                while !is_over.load(SeqCst) {
                    std::fs::write(&one, "").expect("a name comes");
                    waits();
                    std::fs::remove_file(&one).expect("a name goes");
                    waits();
                }
            });
            names.dir(bytes(&at));
            let began = std::time::Instant::now();
            while began.elapsed().as_secs() < 2 {
                names.look_again(bytes(&at));
                looks.fetch_add(1, SeqCst);
            }
            is_over.store(true, SeqCst);
        });
        names.swapped.retain(|one| one.dir == bytes(&at));
        println!("{} of {looks:?} looks say that it was away", names.swapped.len());
        assert_eq!(names.swapped, []);
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// Where the file system does not say when a directory changed, its times say nothing, and the look in each tick stays.
    #[test]
    fn without_the_time_of_the_last_change_nothing_was_away() {
        let at = ready("no-time");
        let there = answer::directory(bytes(&at)).expect("a directory");
        std::thread::sleep(std::time::Duration::from_millis(15));
        std::fs::set_permissions(&at, std::os::unix::fs::PermissionsExt::from_mode(0o700)).expect("other rights");
        let later = answer::directory(bytes(&at)).expect("a directory");
        assert!(later.was_away_since(&there), "with it this is one");
        for (now, was) in [(true, false), (false, true), (false, false)] {
            assert!(!later.told(now).was_away_since(&there.told(was)), "{now} {was}");
        }
        assert!(!there.was_away_since(&there));
        std::fs::remove_dir_all(at).expect("it goes");
    }
}
