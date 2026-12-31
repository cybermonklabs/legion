//! How a path can be opened. A compile that looks at a path by itself gets that beside the content: whether it may read and
//! write what is there, and which error it is where nothing is. The engine has a question for each of the two rights, on which
//! this one rests.

use incremental::message::{Answer, Question};
use incremental::world::{Moment, NO_DIRECTORY, Since, World};
use incremental::{On, Result};
use std::ffi::CString;
use std::fs::Metadata;
use std::io;
use std::os::unix::ffi::OsStrExt as _;
use std::os::unix::fs::MetadataExt as _;
use std::path::Path;
use std::time::{SystemTime, UNIX_EPOCH};

/// The kind of the plug-in's question. The path is what it asks of, from the root or whole.
pub const OPENS: &str = "opens";

/// How [`answer`] begins where something is there that this user can read.
pub const CAN_READ: &str = "to read: yes";

/// Whether this user can read and write what is at `path` now, each with the number of the error where not. A directory on the
/// way that is none, or that this user may not search, gives its own error. A path that leads through a file is `no directory`,
/// the word that the engine and the recorder say for it, and not its number.
pub fn answer(path: &Path) -> Answer {
    let Ok(path) = CString::new(path.as_os_str().as_bytes()) else { return Answer::Unknown };
    let can = |mode| {
        // SAFETY: the path ends with a zero byte and lives until the call ends, which only reads it.
        match unsafe { libc::faccessat(libc::AT_FDCWD, path.as_ptr(), mode, libc::AT_EACCESS) } {
            0 => "yes".to_owned(),
            _ => match io::Error::last_os_error().raw_os_error().unwrap_or_default() {
                libc::ENOTDIR => NO_DIRECTORY.to_owned(),
                number => format!("error {number}"),
            },
        }
    };
    Answer::Found(format!("to read: {}, to write: {}", can(libc::R_OK), can(libc::W_OK)))
}

/// The questions of the engine on which that answer rests: it changes only where one of theirs does. The engine knows of which
/// path they are, and so it decides a module again that opened something here where another one changed nothing but the rights
/// to it.
pub fn rests_on(path: &str) -> Vec<Question> {
    ["read", "write"].map(|what| Question::May(path.to_owned(), what.to_owned())).into()
}

/// The engine's answer about the file at `path`, of which a compile says that nothing is there. The compile does not say why,
/// and the engine has another answer where the path leads through something that is no directory.
pub fn nothing_at(path: &Path) -> Answer {
    match path.metadata() {
        Err(error) if error.kind() == io::ErrorKind::NotADirectory => Answer::Found(NO_DIRECTORY.to_owned()),
        _ => Answer::Absent,
    }
}

/// When a compile began, to see what changed since then. Its record does not say which error it got, nor which rights it
/// found.
pub struct Began {
    world: World,
    moment: Moment,
    time: SystemTime,
}

impl Began {
    /// Now, by the time of `written`, a file that was written right before.
    pub fn now(root: &Path, written: &Path) -> Result<Self> {
        let time = written.metadata().and_then(|there| there.modified()).on(written.display())?;
        Ok(Self { world: World::new(root), moment: Moment::now(time), time })
    }

    fn changed(&self, there: &Metadata) -> bool {
        let since = self.time.duration_since(UNIX_EPOCH).unwrap_or_default();
        (there.ctime(), there.ctime_nsec()) >= (since.as_secs().cast_signed(), i64::from(since.subsec_nanos()))
    }

    /// Whether these are the rights that it had when the compile began. Only root changes those of what is root's.
    fn has_the_rights_of_before(&self, there: &Metadata) -> bool {
        there.uid() == 0 || !self.changed(there)
    }

    /// Whether what a compile opened at `name` can be opened now as it could then. Of a file the engine asks this itself: a
    /// record whose file changed while the unit ran is incomplete (`{"file":"x"} changed while it ran`). It lets a directory
    /// pass, whose time also changes with each new entry, and then nobody can tell whether its rights changed too.
    pub fn opens_as_before(&self, name: &str) -> bool {
        let there = self.world.place(name).metadata();
        there.is_ok_and(|there| !there.is_dir() || self.has_the_rights_of_before(&there))
    }

    /// Whether nothing was at `name` for the same reason all the time, as far as the times of all that is on the way show it.
    pub fn is_missing_as_before(&self, name: &str) -> bool {
        if self.world.since(&Question::File(name.to_owned()), self.moment, false) != Since::Same {
            return false;
        }
        // The engine lets a directory pass that got another entry, and its rights can have changed before that. Those above
        // the project let the compile itself pass, and only root changes those that are root's.
        let there = self.world.place(name).ancestors().find_map(|path| path.canonicalize().ok());
        let mut way =
            there.iter().flat_map(|there| there.ancestors()).filter(|dir| !self.world.root().starts_with(dir));
        way.all(|dir| dir.metadata().is_ok_and(|there| self.has_the_rights_of_before(&there)))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;
    use std::fs::{self, Permissions};
    use std::os::unix::fs::PermissionsExt as _;
    use std::path::PathBuf;
    use std::time::Duration;

    struct Dir(PathBuf);

    impl Dir {
        fn new(name: &str) -> Self {
            let dir = std::env::temp_dir().join(format!("leanplug-opens-{name}-{}", std::process::id()));
            let _ = fs::remove_dir_all(&dir);
            fs::create_dir_all(dir.join("deep/deeper")).unwrap();
            fs::write(dir.join("file"), "1").unwrap();
            Self(dir.canonicalize().unwrap())
        }

        fn says(&self, path: &str) -> String {
            let Answer::Found(text) = answer(&self.0.join(path)) else { panic!("{path} has no answer") };
            text
        }

        fn mode(&self, path: &str, mode: u32) {
            fs::set_permissions(self.0.join(path), Permissions::from_mode(mode)).unwrap();
        }

        /// The moment that is now, some time after all that was done before.
        fn began(&self) -> Began {
            let written = self.0.join("written");
            std::thread::sleep(Duration::from_millis(30));
            fs::write(&written, "").unwrap();
            let began = Began::now(&self.0, &written).unwrap();
            std::thread::sleep(Duration::from_millis(30));
            began
        }
    }

    impl Drop for Dir {
        fn drop(&mut self) {
            self.mode("deep", 0o755);
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    /// Whether rights bind whoever runs this test: they do not bind root.
    fn is_bound(dir: &Dir) -> bool {
        dir.mode("file", 0);
        let is_bound = fs::read(dir.0.join("file")).is_err();
        dir.mode("file", 0o644);
        if !is_bound {
            eprintln!("UNKNOWN: access rights do not bind this user, so this test shows nothing of them");
        }
        is_bound
    }

    #[test]
    fn each_error_and_each_right_is_another_answer() {
        let dir = Dir::new("answers");
        assert_eq!(dir.says("file"), "to read: yes, to write: yes");
        assert_eq!(dir.says("none/x"), "to read: error 2, to write: error 2");
        assert_eq!(dir.says("file/x"), "to read: no directory, to write: no directory");
        if is_bound(&dir) {
            dir.mode("file", 0o444);
            assert_eq!(dir.says("file"), "to read: yes, to write: error 13");
            dir.mode("deep", 0o600);
            assert_eq!(dir.says("deep/none"), "to read: error 13, to write: error 13");
        }
    }

    /// The engine keeps the answer for as long as those on which it rests stay the same.
    #[test]
    fn no_two_answers_rest_on_the_same() {
        let dir = Dir::new("rests");
        std::os::unix::fs::symlink("none", dir.0.join("link")).unwrap();
        let mut all: BTreeMap<Vec<Answer>, String> = BTreeMap::new();
        let mut look = |path: &str| {
            // A new one each time, which remembers nothing.
            let world = World::new(&dir.0);
            let rests_on: Option<Vec<Answer>> = rests_on(path).iter().map(|one| world.answer(one)).collect();
            let rests_on = rests_on.unwrap();
            assert!(!rests_on.contains(&Answer::Unknown), "{path}");
            let says = dir.says(path);
            let before = all.insert(rests_on.clone(), says.clone());
            assert!(before.is_none_or(|before| before == says), "{path} is {says} for {rests_on:?}, as another one");
        };
        for path in ["file", "deep", "none", "none/x", "file/x", "link", "deep/none"] {
            look(path);
        }
        let mut count = 3;
        if is_bound(&dir) {
            for mode in [0o444, 0o222, 0] {
                dir.mode("file", mode);
                look("file");
            }
            dir.mode("deep", 0o600);
            look("deep/none");
            count = 6;
        }
        assert_eq!(all.len(), count, "{all:?}");
    }

    #[test]
    fn nothing_is_there_as_the_engine_says_it() {
        let dir = Dir::new("nothing");
        std::os::unix::fs::symlink("file/x", dir.0.join("link")).unwrap();
        let world = World::new(&dir.0);
        let missing = ["none", "none/x", "file/x", "file/x/y", "link", "deep/none"];
        for path in missing {
            let says = world.answer(&Question::File(path.to_owned()));
            assert_eq!(Some(nothing_at(&dir.0.join(path))), says, "{path}");
        }
        let count = missing.iter().filter(|path| nothing_at(&dir.0.join(path)) == Answer::Absent).count();
        assert_eq!(count, 3, "and three of them lead through a file");
    }

    #[test]
    fn a_path_that_was_missing_all_the_time_is_the_same() {
        let dir = Dir::new("since");
        let began = dir.began();
        assert!(began.is_missing_as_before("deep/none") && began.is_missing_as_before("file/none"));
        dir.mode("deep", 0o700);
        assert!(!began.is_missing_as_before("deep/none"));
        dir.mode("file", 0o600);
        assert!(!began.is_missing_as_before("file/none"));
    }

    #[test]
    fn a_directory_that_was_opened_and_then_shut_is_seen() {
        let dir = Dir::new("shut");
        if !is_bound(&dir) {
            return;
        }
        std::thread::sleep(Duration::from_millis(30));
        let began = dir.began();
        assert!(began.opens_as_before("deep") && began.opens_as_before("deep/deeper") && began.opens_as_before("file"));
        dir.mode("deep/deeper", 0o111);
        assert!(!began.opens_as_before("deep/deeper"));
        assert!(began.opens_as_before("deep"));
        dir.mode("deep", 0o333);
        std::thread::sleep(Duration::from_millis(30));
        fs::write(dir.0.join("deep/new"), "").unwrap();
        assert!(!began.opens_as_before("deep"), "the new entry has a later time than the change of rights");
        assert!(!began.opens_as_before("gone"));
    }

    #[test]
    fn a_right_that_came_after_the_look_is_seen() {
        let dir = Dir::new("came-later");
        if !is_bound(&dir) {
            return;
        }
        dir.mode("file", 0);
        dir.mode("deep/deeper", 0o111);
        let began = dir.began();
        assert!(began.is_missing_as_before("file") && began.is_missing_as_before("deep/deeper"));
        dir.mode("file", 0o644);
        dir.mode("deep/deeper", 0o755);
        assert!(!began.is_missing_as_before("file"));
        assert!(!began.is_missing_as_before("deep/deeper"));
    }

    #[test]
    fn a_new_entry_hides_no_change_of_rights_on_the_way() {
        let dir = Dir::new("hidden");
        let began = dir.began();
        assert!(began.is_missing_as_before("deep/deeper/none"));
        dir.mode("deep", 0o700);
        std::thread::sleep(Duration::from_millis(30));
        fs::write(dir.0.join("deep/new"), "").unwrap();
        assert!(!began.is_missing_as_before("deep/deeper/none"));
    }

    #[test]
    fn a_file_that_came_where_a_directory_was_missing_is_seen() {
        let dir = Dir::new("came");
        let began = dir.began();
        assert_eq!(dir.says("late/x"), "to read: error 2, to write: error 2");
        fs::write(dir.0.join("late"), "").unwrap();
        assert_eq!(dir.says("late/x"), "to read: no directory, to write: no directory");
        assert!(!began.is_missing_as_before("late/x"));
    }
}
