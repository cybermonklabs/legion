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
//! moves something or makes a link. The work does none of that unseen, so nobody looks again before it does. What is outside the
//! work can do it unseen, as the client does between two units. So each begin and each end of a unit has all looked at once more,
//! and only such a change in the middle of a unit is not seen.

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

/// The one text of each directory that was seen.
#[derive(Default)]
pub struct Names {
    dirs: HashMap<(u64, u64), Vec<u8>>,
    /// How many units began or ended until now.
    pub now: usize,
    /// Those that are at their own text, each with [`Names::now`] at the last look.
    plain: HashMap<Vec<u8>, usize>,
    /// Where a call was to change that. The recorder sees a call before the kernel makes it, so what a look finds there can be
    /// what was there before, and no such place is ever among the others again.
    turned: HashSet<Vec<u8>>,
}

/// As many links as the kernel follows in one path.
const LINKS: usize = 40;

impl Names {
    /// The place to which a path leads. `follow` says whether a link at its end is followed.
    pub fn place(&mut self, path: &[u8], follow: bool) -> Place {
        // Nearly every path has no link on its way. Then the closest directory that is there says so by its text.
        if !path.split(|byte| *byte == b'/').any(|name| name == b"..") {
            let (mut up, mut rest) = (split(path).0, path);
            let text = loop {
                match self.dir(up) {
                    Some(text) => break text,
                    None if up == b"/" => break b"/".to_vec(), // nobody gets there
                    None => (up, rest) = (split(up).0, up),
                }
            };
            let goes_on = follow || rest.len() < path.len();
            if text == up && !(goes_on && is_link(rest)) {
                // Where a directory on the way is missing, or no directory, what is made there makes another answer below.
                let by = if rest.len() < path.len() { vec![rest.to_vec()] } else { Vec::new() };
                return Place { name: path.to_vec(), by };
            }
        }
        self.walk(path, follow)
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
                Ok(S_IFDIR) => at = next,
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
        let dir = self.dir(dir).unwrap_or_else(|| self.text(dir));
        join(&dir, name)
    }

    /// The call can take away the directory at this name, put another one there, or a link. With `is_moved` there is a directory
    /// that goes with all below it.
    pub fn turns(&mut self, name: &[u8], is_moved: bool) {
        self.turned.insert(name.to_vec());
        self.plain.remove(name);
        if is_moved {
            self.plain.retain(|dir, _| !below(dir, name));
        }
    }

    /// The one text of a directory that is there.
    fn dir(&mut self, dir: &[u8]) -> Option<Vec<u8>> {
        if self.plain.get(dir) == Some(&self.now) {
            return Some(dir.to_vec());
        }
        let text = self.dir_now(dir)?;
        // The kernel changes what is below `/proc` itself.
        if text == dir && !answer::is_made_up(dir) && !ups(dir).any(|up| self.turned.contains(up)) {
            self.plain.insert(text.clone(), self.now);
        }
        Some(text)
    }

    fn dir_now(&mut self, dir: &[u8]) -> Option<Vec<u8>> {
        let number = |path: &[u8]| {
            let there = answer::stat(path, true).ok()?;
            (there.st_mode & S_IFMT == S_IFDIR).then_some((there.st_dev, there.st_ino))
        };
        let it = number(dir)?;
        if let Some(text) = self.dirs.get(&it)
            && (text == dir || number(text) == Some(it))
        {
            return Some(text.clone());
        }
        let real = mem::realpath(dir)?;
        let text = if real == b"/" { real } else { self.text(&real) };
        self.dirs.insert(it, text.clone());
        Some(text)
    }
}

fn is_link(path: &[u8]) -> bool {
    answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK)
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
        let mut name = |path: &str| {
            names.now += 1;
            names.place(bytes(&at.join(path)), true).name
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
        names.turns(bytes(&sub), false);
        assert!(name(&mut names, "real/sub/x").by.is_empty(), "it is there until the kernel makes the call");
        std::fs::remove_dir(&sub).expect("it goes");
        assert!(is_missing(name(&mut names, "real/sub/x")));
        // The same for all below a directory that is moved, and with a link in its place.
        assert_eq!(name(&mut names, "a/b/x").name, bytes(&at.join("a/b/x")));
        names.turns(bytes(&at.join("a")), true);
        assert_eq!(name(&mut names, "a/b/x").name, bytes(&at.join("a/b/x")));
        std::fs::rename(at.join("a"), real.join("a")).expect("it moves");
        symlink("real/a", at.join("a")).expect("a link in its place");
        assert_eq!(name(&mut names, "a/b/x").name, bytes(&real.join("a/b/x")));
        std::fs::remove_dir_all(at).expect("it goes");
    }

    #[test]
    fn a_directory_without_a_link_on_its_way_is_looked_at_once_for_a_unit() {
        let at = ready("kept");
        let mut names = Names::default();
        let path = at.join("real/sub/x");
        assert!(names.place(bytes(&path), true).by.is_empty());
        std::fs::remove_dir(at.join("real/sub")).expect("it goes");
        assert!(names.place(bytes(&path), true).by.is_empty(), "nobody of the work did that");
        names.now += 1;
        assert_eq!(names.place(bytes(&path), true).by, [bytes(&at.join("real/sub"))]);
        std::fs::remove_dir_all(at).expect("it goes");
    }
}
