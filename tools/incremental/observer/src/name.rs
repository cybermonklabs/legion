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
//! between two units. So such a directory is looked at once at each begin and each end of a unit, and where the work changed something
//! below it, in each tick of the clock too. If it is another one then, by its number, and no call of the work was to turn it, a stranger
//! did that. Where the work changed nothing, no answer rests on the name alone: each question there has a look of its own, and at the end
//! of the unit one more.

use crate::own::{below, join, split, ups};
use crate::{answer, mem};
use libc::*;
use std::collections::{HashMap, HashSet};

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

/// A stranger took a directory away or put another one in its place.
#[derive(Debug, PartialEq, Eq)]
pub struct Swapped {
    pub dir: Vec<u8>,
    /// How many units had begun or ended at the last look that found it as it was.
    pub seen: usize,
    /// Only the time at which it was made is another one. On an overlay that is also so where the work is the first to write into
    /// a directory from below.
    pub is_only_younger: bool,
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
    dirs: HashMap<Number, Vec<u8>>,
    now: Now,
    /// Those that are at their own text.
    plain: HashMap<Vec<u8>, Kept>,
    pub swapped: Vec<Swapped>,
    /// Where a call was to change that, and whether a link can be there since. The recorder sees a call before the kernel makes
    /// it, so what a look finds there can be what was there before, and no such place is ever among the others again.
    turned: HashMap<Vec<u8>, bool>,
    /// Where the work changed something, or was to, and each directory above that.
    touched: HashSet<Vec<u8>>,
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

    /// The place to which a path leads. `follow` says whether a link at its end is followed.
    pub fn place(&mut self, path: &[u8], follow: bool) -> Place {
        self.place_with(path, follow).0
    }

    /// The same, and what is at the path itself, where that took a look. So who asks for that next needs no other one.
    pub fn place_with(&mut self, path: &[u8], follow: bool) -> (Place, Option<There>) {
        let mut found = None;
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
                let there = answer::stat(rest, false);
                let is_link = there.is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK);
                found = Some(there).filter(|_| rest.len() == path.len());
                is_link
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
        if turn == Turn::Moves {
            self.plain.retain(|dir, _| !below(dir, name));
        }
    }

    /// The one text of a directory that is there, and whether this is its path without a link on the way.
    pub fn dir(&mut self, dir: &[u8]) -> Option<(Vec<u8>, bool)> {
        if self.is_known(dir) {
            return Some((dir.to_vec(), true));
        }
        self.look_at(dir)
    }

    /// Whether a directory is at its own text by a look that is still good.
    fn is_known(&self, dir: &[u8]) -> bool {
        let is_good = |had: &Kept| had.at == self.now || had.at.0 == self.now.0 && !self.touched.contains(dir);
        self.plain.get(dir).is_some_and(is_good)
    }

    /// The work is to change something at this name.
    pub fn touches(&mut self, name: &[u8]) {
        // Where one is in, all above it are.
        for up in ups(name) {
            if !self.touched.insert(up.to_vec()) {
                break;
            }
        }
    }

    /// Whether the way to a directory goes through a link by now, though it is at its own text: where it was moved, and a link
    /// to it was put in its place, or in the place of one above it.
    fn is_by_link(&self, dir: &[u8]) -> bool {
        ups(dir).any(|up| self.turned.get(up) == Some(&true)) && mem::realpath(dir).as_deref() != Some(dir)
    }

    /// Looks at a directory that was at its own text the last time, whenever that was.
    pub fn look_again(&mut self, dir: &[u8]) {
        if self.plain.contains_key(dir) {
            self.look_at(dir);
        }
    }

    fn look_at(&mut self, dir: &[u8]) -> Option<(Vec<u8>, bool)> {
        let there = answer::directory(dir);
        let text = there.and_then(|(number, _)| self.text_of(dir, number));
        let now = there.filter(|_| text.as_deref() == Some(dir) && !self.is_by_link(dir));
        if let Some(had) = self.plain.remove(dir)
            && now != Some((had.number, had.born))
        {
            let is_only_younger = now.is_some_and(|(number, _)| number == had.number);
            self.swapped.push(Swapped { dir: dir.to_vec(), seen: had.at.0, is_only_younger });
        }
        // The kernel changes what is below `/proc` itself.
        if let Some((number, born)) = now
            && !answer::is_made_up(dir)
            && !ups(dir).any(|up| self.turned.contains_key(up))
        {
            self.plain.insert(dir.to_vec(), Kept { number, born, at: self.now });
        }
        text.map(|text| (text, now.is_some()))
    }

    /// The one text of the directory with this number, which is at `dir`.
    fn text_of(&mut self, dir: &[u8], number: Number) -> Option<Vec<u8>> {
        if let Some(text) = self.dirs.get(&number)
            && (text == dir || answer::directory(text).is_some_and(|(it, _)| it == number))
        {
            return Some(text.clone());
        }
        let real = mem::realpath(dir)?;
        let text = if real == b"/" { real } else { self.text(&real) };
        self.dirs.insert(number, text.clone());
        Some(text)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::ffi::OsStrExt;
    use std::os::unix::fs::symlink;
    use std::path::{Path, PathBuf};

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

    /// Where the work changed nothing, each question looks for itself, so the name of a directory waits for the next begin or end of a
    /// unit. Where it did, an answer can rest on the name alone.
    #[test]
    fn a_directory_is_looked_at_in_each_tick_only_where_the_work_changed_something() {
        let at = ready("touched");
        let sub = at.join("real/sub");
        let mut names = Names::default();
        let swaps = |names: &mut Names, now: usize| {
            names.at(now).place(bytes(&sub.join("x")), true);
            let old = at.join(format!("old-{now}"));
            std::fs::rename(&sub, if old.exists() { at.join("older") } else { old }).expect("it moves");
            std::fs::create_dir(&sub).expect("another one");
            std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
            names.at(now).place(bytes(&sub.join("x")), true);
            std::mem::take(&mut names.swapped)
        };
        let swapped = |seen| vec![Swapped { dir: bytes(&sub).to_vec(), seen, is_only_younger: false }];
        assert_eq!(swaps(&mut names, 1), [], "nothing rests on it");
        names.at(2).place(bytes(&sub.join("x")), true);
        assert_eq!(std::mem::take(&mut names.swapped), swapped(1), "a unit began or ended");
        names.touches(bytes(&at.join("real/other")));
        assert_eq!(swaps(&mut names, 3), [], "beside it is not below it");
        names.at(4).place(bytes(&sub.join("x")), true);
        names.swapped.clear();
        names.touches(bytes(&sub.join("deep/down")));
        assert_eq!(swaps(&mut names, 4), swapped(4));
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
        let swapped = |seen, is_only_younger| vec![Swapped { dir: bytes(&sub).to_vec(), seen, is_only_younger }];
        assert_eq!(looks(1), (true, vec![]));
        assert_eq!(looks(2), (true, vec![]));
        std::fs::rename(&sub, at.join("old")).expect("it moves");
        std::fs::create_dir(&sub).expect("another one");
        assert_eq!(looks(3), (true, swapped(2, false)));
        assert_eq!(looks(4), (true, vec![]));
        std::fs::remove_dir(&sub).expect("it goes");
        assert_eq!(looks(5), (false, swapped(4, false)));
        assert_eq!(looks(6), (false, vec![]));
        // A new one can get the number of the one that is gone, and then only the time at which it was made tells them apart.
        // Whatever runs beside this can take that number first.
        std::fs::create_dir(&sub).expect("one more");
        assert_eq!(looks(7), (true, vec![]));
        let number = || answer::directory(bytes(&sub)).expect("it is there").0;
        let (mut now, mut is_same) = (7, false);
        while !is_same && now < 207 {
            std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
            let had = number();
            std::fs::remove_dir(&sub).expect("it goes");
            std::fs::create_dir(&sub).expect("one more");
            is_same = number() == had;
            now += 1;
            assert_eq!(looks(now), (true, swapped(now - 1, is_same)));
        }
        assert!(is_same, "no new directory got the number of the one that was gone, so this shows nothing");
        std::fs::remove_dir_all(at).expect("it goes");
    }
}
