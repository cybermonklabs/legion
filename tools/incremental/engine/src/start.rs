//! Starts a plug-in, watched or not.
//!
//! If a run is watched is a setting of each run, because watching costs time. [`Plain`] starts a program and sees nothing.
//! [`recorder`] starts it under the general recorder, which says for each unit what its processes used.

use crate::message::{Answer, Observer, Question};
use crate::world::{Stamps, digest};
use crate::{Error, On, Result};
use std::ffi::OsString;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};

/// The path at which a watched plug-in marks where a unit begins and ends. It is told in `INCREMENTAL_MARK`, and nothing is
/// ever there. It is the same in each run, so that it makes no difference to what the work does.
pub const MARK: &str = "/incremental-mark";

/// What a client says about watching.
#[derive(Clone, Debug, Default)]
pub struct Watch {
    /// The variables that the plug-in is given, beside `PATH`. Nobody sees which of them a unit reads, so each counts for
    /// every unit, and the plug-in gets no other. Where `environment` says the values, these are its names.
    pub given: Vec<String>,
    /// The environment of work that the client starts itself, which is not this process's: each variable with its value, as
    /// the work gets it. Where it is `None`, the work gets the variables of this process that `given` names.
    ///
    /// The engine looks at the variables of its own process, and nobody tells it what the client gives the work in a later run. So each
    /// question about a variable has no answer in a record of this work, and the unit runs again each time. A client that wants it kept
    /// puts the values into what it says of the unit itself, such as its key, and leaves these questions out of the record.
    pub environment: Option<Vec<(String, OsString)>>,
    /// What the client accepts not to know or not to compare ([`accepts`]).
    pub accepted: Vec<String>,
    /// The digests that are known already, so that no file is read for one. They spare the recorder a read, and change no
    /// answer.
    pub stamps: Stamps,
    /// Where the work writes its results. What a process asked about a path below one of these, and then wrote there
    /// itself, is no input: it is the work's own, as the outputs that a unit names are ([`Started::seen`]). A client that
    /// starts one piece of work for itself gives them here, because it has no unit whose outputs say it.
    pub results: Vec<PathBuf>,
    /// The program marks no unit, such as a load program: it is told no path to mark, and a look at that path is a look at
    /// a path where nothing is, as any other. So nothing that it used goes to a unit, out of [`Started::whole`].
    pub unmarked: bool,
    /// What the work writes to its standard error comes out of its output pipe too ([`Started::pipes`]), for a client that
    /// keeps the two as one log. Else it goes where this process writes its errors.
    pub errors_into_output: bool,
}

/// What the engine hands a program that it starts under the recorder, beside the requests on its input, as it is sent. None
/// of it comes from a file, so the recorder sees none of it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Handover {
    /// The program and its arguments.
    pub command: Vec<OsString>,
    /// The real path of the directory in which it starts.
    pub root: PathBuf,
    /// Its environment, by name, as it gets it.
    pub environment: Vec<(String, OsString)>,
    /// The variables that the recorder notes for each of its processes.
    pub variables: Vec<String>,
    /// What the recorder is told that the client accepts.
    pub accepted: Vec<String>,
    /// The path at which it marks units, where it does.
    pub mark: Option<OsString>,
}

/// The environment of a plug-in: `PATH` and these variables, as far as this process has them, or all that this process has.
/// `PWD` names the root, by its real path as the plug-in's working directory: a path by a link that brought this process there
/// would tell its units where the project is, and no question would say so.
pub fn environment(given: Option<&[String]>, root: &Path) -> Vec<(OsString, OsString)> {
    let is_given = |name: &OsString| given.is_none_or(|given| name == "PATH" || given.iter().any(|one| name == &**one));
    let at_root = |(name, value): (OsString, OsString)| {
        let value = if name == "PWD" { root.as_os_str().to_owned() } else { value };
        (name, value)
    };
    let mut all: Vec<_> = std::env::vars_os().filter(|(name, _)| is_given(name)).map(at_root).collect();
    all.sort_unstable();
    all
}

/// The answer to [`Question::Variables`] for this environment.
pub fn variables(environment: &[(OsString, OsString)]) -> Answer {
    let names: Vec<&OsString> = environment.iter().map(|(name, _)| name).collect();
    Answer::Found(format!("{names:?}"))
}

/// The answer to [`Question::Arguments`] for what stands behind the program in its command, before it is hidden
/// ([`World::hide`](crate::world::World::hide)), since one can be a password.
pub fn arguments(command: &[OsString]) -> Answer {
    Answer::Found(digest(format!("{:?}", command.get(1..).unwrap_or_default()).as_bytes()))
}

pub use crate::accept::accepts;

/// What a unit used, as the recorder saw it.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Seen {
    /// What this unit alone used, with the answers that it got.
    pub own: Vec<(Question, Answer)>,
    /// Lists that are new, each with its name and the answers that the work got. No two ever have the same name.
    pub lists: Vec<(String, Vec<(Question, Answer)>)>,
    /// The names of all lists that count for this unit, those that came with an earlier unit included.
    pub names: Vec<String>,
    /// What the unit used and the recorder could not see, or `None` where it saw all.
    pub missing: Option<String>,
    /// Whether something at a path that it used was another thing before it ended, so that nobody knows which it saw.
    pub moved: bool,
    /// The digests of the files that it had to read since the last unit.
    pub stamps: Stamps,
    /// The programs, each by the real path of its file, that learned where the root is: each is why the record asks
    /// [`Question::Place`] of the root. A client that knows what one of them does with that can judge whether the result
    /// holds in another checkout.
    pub knows_root: std::collections::BTreeSet<String>,
    /// Each place that the unit changed by a call that the recorder saw, by its real path, with the moment of the last such call
    /// there, in nanoseconds of the system clock ([`crate::message::Own::changed_at`]).
    pub changed_at: Vec<(PathBuf, u64)>,
}

/// A way to start a program.
pub trait Start {
    /// Starts it in this directory.
    fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>>;
}

/// The input and the output of a program that runs.
pub type Pipes = (Box<dyn Write>, Box<dyn Read + Send>);

/// A program that runs.
pub trait Started {
    /// Takes its input and its output. They can be taken once.
    fn pipes(&mut self) -> Option<Pipes>;
    /// Takes what its first line says: the location of each place beside the root, by the name of the place, and the variables of
    /// which it hears itself who reads them.
    fn greeted(&mut self, _places: Vec<(String, String)>, _hears: Vec<String>) {}
    /// Whether this program is watched, and some process of it marked the begin of this unit.
    fn is_marked(&mut self, unit: &str) -> bool;
    /// What a unit used that has just ended and made these files, or `None` where nobody watched. The plug-in answers for
    /// the paths in `parts` and for all below them, so nothing about them is missing.
    fn seen(&mut self, unit: &str, made: &[PathBuf], parts: &[PathBuf]) -> Option<Seen>;
    /// Which of these files, with all below them, the program of a unit used only to start, before its look at
    /// `$INCREMENTAL_MARK/ready/<unit>`. Each is named as in the questions. There are none where nobody watched.
    fn at_start(&mut self, _unit: &str, _files: &[PathBuf]) -> Vec<String> {
        Vec::new()
    }
    /// Which of these files the program of a unit used as it started, and were one and the same file at each later use too. Each is
    /// named as in the questions. There are none where nobody watched.
    fn unchanged(&mut self, _unit: &str, _files: &[PathBuf]) -> Vec<String> {
        Vec::new()
    }
    /// What of these files, with all below them, only these programs used for a unit. Each is named as in the questions. It
    /// has to be asked before [`Started::seen`]. There is nothing where nobody watched.
    fn used_by(&mut self, _unit: &str, _files: &[PathBuf], _programs: &[PathBuf]) -> Vec<String> {
        Vec::new()
    }
    /// Whether anything of a unit looked at one of these paths, in whatever way, or nobody can tell. It has to be asked before
    /// [`Started::seen`].
    fn looked_at(&mut self, _unit: &str, _files: &[PathBuf]) -> bool {
        true
    }
    /// Those of these files, with all below them, that were not there whenever a unit looked at them, without those in `but`. Each
    /// is named as in the questions. It has to be asked before [`Started::seen`]. There are none where nobody watched.
    fn missed(&mut self, _unit: &str, _files: &[PathBuf], _but: &[PathBuf]) -> Vec<String> {
        Vec::new()
    }
    /// What its processes used outside the units, where the client accepts [`PLUG_IN`]. It is in the record of a unit only
    /// if the same family of processes did that unit.
    fn beside(&mut self) -> Vec<(Question, Answer)>;
    /// What it and all that it started used, for a program that marks no unit, or `None` where nobody watched. The arguments
    /// with which it started are not in it: whoever starts it knows them. Nothing is missing about the paths in `parts` or
    /// below them, as for a unit ([`Started::seen`]).
    fn whole(&mut self, _parts: &[PathBuf]) -> Option<Seen> {
        None
    }
    /// Ends it and all that it started: where it is watched also what left it, else what is still below it.
    fn kill(&mut self);
    /// Waits until it ends. Gives how it failed, or `None` where it did not.
    fn wait(&mut self) -> Result<Option<String>>;
}

/// Whether somebody has this file open for writing, or mapped so. Fails where nobody can tell.
pub fn is_open_for_writing(file: &std::fs::File) -> std::result::Result<bool, i32> {
    #[cfg(test)]
    if tests::NOBODY_TELLS.get() {
        return Err(libc::EACCES);
    }
    watched::is_open_for_writing(file)
}

/// How many milliseconds after its last change the answer that nobody has it open for writing stands for the file at this path: 0
/// where it does at once, and `None` where it never does.
pub(crate) fn nobody_stands_after(path: &Path) -> Option<i64> {
    #[cfg(test)]
    if let Some(planted) = tests::NOBODY_STANDS.get() {
        return planted;
    }
    watched::nobody_stands_after(path)
}

/// Names a directory in which a file can be made for a moment, to try what the file system there tells of a write.
pub(crate) fn try_in(dir: PathBuf) {
    watched::try_in(dir);
}

/// Whether whatever changes from now on at this path gets a later time than this one, which is the last that it had. `None` where
/// the system does not say.
pub fn tells(path: &Path, changed: (i64, i64)) -> Option<bool> {
    watched::tells(path, changed)
}

/// Where the link at this path leads, as it is now. The recorder and the engine keep that for the stamp of the link, so a second
/// read costs one look.
pub fn read_link(path: &Path) -> std::io::Result<std::path::PathBuf> {
    watched::read_link(path)
}

/// Starts a program and does not watch it.
#[derive(Default)]
pub struct Plain {
    /// The variables that it is given beside `PATH`, or `None` where it gets all that this process has.
    pub given: Option<Vec<String>>,
}

impl Start for Plain {
    fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
        let [program, arguments @ ..] = command else { return Err(Error::new("there is no program to start")) };
        let root = root.canonicalize().on(root.display())?;
        let process = Command::new(program)
            .args(arguments)
            .env_clear()
            .envs(environment(self.given.as_deref(), &root))
            .current_dir(&root)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .on(program.display())?;
        Ok(Box::new(process))
    }
}

impl Started for Child {
    fn pipes(&mut self) -> Option<Pipes> {
        let (to, from) = self.stdin.take().zip(self.stdout.take())?;
        Some((Box::new(to), Box::new(from)))
    }

    fn is_marked(&mut self, _: &str) -> bool {
        false
    }

    fn seen(&mut self, _: &str, _: &[PathBuf], _: &[PathBuf]) -> Option<Seen> {
        None
    }

    fn beside(&mut self) -> Vec<(Question, Answer)> {
        Vec::new()
    }

    fn kill(&mut self) {
        // First all that it started, while each is still below it: a worker that it kept would hold on to what the program
        // had, as a lock, and a new start of the program would wait for that.
        kill_below(self.id());
        let _ = Child::kill(self);
        let _ = Child::wait(self);
    }

    fn wait(&mut self) -> Result<Option<String>> {
        let status = Child::wait(self).on("its end")?;
        Ok((!status.success()).then(|| status.to_string()))
    }
}

/// Kills each process below this one. Each is first stopped, so that none starts another one while this looks for them.
/// What escapes it: a process that left the tree before, as its parent ended and init took it in (a daemon that forked
/// twice), and all of them where the program `kill` is not on `PATH`, which leaves them alive and says nothing.
fn kill_below(pid: u32) {
    let mut all: Vec<u32> = Vec::new();
    for _ in 0..100 {
        let new: Vec<u32> = below(pid).into_iter().filter(|one| !all.contains(one)).collect();
        if new.is_empty() {
            break;
        }
        signal("STOP", &new);
        all.extend(new);
    }
    signal("KILL", &all);
}

/// The processes below this one now, as `/proc` has them.
fn below(pid: u32) -> Vec<u32> {
    let parent_of = |entry: std::fs::DirEntry| -> Option<(u32, u32)> {
        let child = entry.file_name().to_str()?.parse().ok()?;
        // The name of the program stands in brackets and may hold anything, also what is no text: the kernel cuts it at 15 bytes, in
        // the middle of a letter too. The parent is the second field after it.
        let stat = String::from_utf8_lossy(&std::fs::read(entry.path().join("stat")).ok()?).into_owned();
        let parent = stat.rsplit_once(')')?.1.split_whitespace().nth(1)?.parse().ok()?;
        Some((child, parent))
    };
    let all: Vec<(u32, u32)> =
        std::fs::read_dir("/proc").into_iter().flatten().flatten().filter_map(parent_of).collect();
    let mut found = vec![pid];
    let mut at = 0;
    while let Some(&parent) = found.get(at) {
        found.extend(all.iter().filter(|(_, of)| *of == parent).map(|(child, _)| *child));
        at += 1;
    }
    found.split_off(1)
}

/// Sends this signal to these processes, by the program `kill`, as the engine has no unsafe code.
fn signal(name: &str, pids: &[u32]) {
    if !pids.is_empty() {
        let mut kill = Command::new("kill");
        kill.arg(format!("-{name}")).args(pids.iter().map(u32::to_string));
        let _ = kill.stdout(Stdio::null()).stderr(Stdio::null()).status();
    }
}

#[cfg(not(all(target_os = "linux", target_arch = "x86_64")))]
mod watched {
    use super::*;

    pub fn recorder(_: Watch) -> Result<Box<dyn Start>> {
        Err(Error::new("a run can only be watched on Linux with an x86-64 processor"))
    }

    pub fn may(_: &std::path::Path, _: &str) -> Answer {
        Answer::Unknown
    }

    pub fn host(_: &str) -> Answer {
        Answer::Unknown
    }

    pub fn refused(_: &Question, _: &std::path::Path) -> Answer {
        Answer::Unknown
    }

    pub fn is_open_for_writing(_: &std::fs::File) -> std::result::Result<bool, i32> {
        Err(libc::ENOSYS)
    }

    pub fn nobody_stands_after(_: &std::path::Path) -> Option<i64> {
        None
    }

    pub fn try_in(_: PathBuf) {}

    pub fn tells(_: &std::path::Path, _: (i64, i64)) -> Option<bool> {
        None
    }

    pub fn read_link(path: &std::path::Path) -> std::io::Result<std::path::PathBuf> {
        std::fs::read_link(path)
    }

    pub const NEVER_SEEN: &[&str] = &[];
    pub const ABILITIES: &[(&str, &str)] = &[];
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
mod watched {
    use super::*;
    use crate::world::{Known, ReadOnce, Stamp};
    use observer::{Ask, Got, Settings};
    use std::collections::BTreeSet;
    use std::sync::Arc;

    pub use observer::answer::is_open_for_writing;
    pub use observer::nobody::try_in;
    pub use observer::{ABILITIES, NEVER_SEEN};
    pub fn nobody_stands_after(path: &Path) -> Option<i64> {
        observer::nobody::stands_after(std::os::unix::ffi::OsStrExt::as_bytes(path.as_os_str()))
    }

    pub fn tells(path: &Path, changed: (i64, i64)) -> Option<bool> {
        Some(observer::answer::tells(std::os::unix::ffi::OsStrExt::as_bytes(path.as_os_str()), changed))
    }

    pub fn read_link(path: &Path) -> std::io::Result<std::path::PathBuf> {
        use std::os::unix::ffi::{OsStrExt, OsStringExt};
        let to = observer::answer::read_link(path.as_os_str().as_bytes()).map_err(std::io::Error::from_raw_os_error)?;
        Ok(OsString::from_vec(to).into())
    }

    pub fn recorder(watch: Watch) -> Result<Box<dyn Start>> {
        Ok(Box::new(Recorder(watch)))
    }

    /// What a program that is started under the recorder in this way gets.
    fn handover(watch: &Watch, command: &[OsString], root: &Path) -> Result<Handover> {
        let Watch { given, environment: of_work, accepted, unmarked, .. } = watch;
        let root = root.canonicalize().on(root.display())?;
        let named = |(name, value): (OsString, OsString)| Some((name.into_string().ok()?, value));
        let mut environment: Vec<(String, OsString)> = match of_work {
            Some(of_work) => of_work.clone(),
            None => super::environment(Some(given), &root).into_iter().filter_map(named).collect(),
        };
        // Nobody sees which variable a unit read, so each that the work has counts for it, and one that it has and that is
        // not named here is a gap of the record.
        let mut variables = vec!["PATH".to_owned()];
        variables.extend(given.iter().filter(|name| *name != "PATH").cloned());
        let mark = (!unmarked).then(|| OsString::from(MARK));
        if let Some(mark) = &mark {
            environment.push((observer::MARK.to_owned(), mark.clone()));
        }
        Ok(Handover { command: command.to_vec(), root, environment, variables, accepted: accepted.clone(), mark })
    }

    pub fn may(path: &Path, what: &str) -> Answer {
        answer(observer::answer::may(path.as_os_str().as_encoded_bytes(), what))
    }

    pub fn host(name: &str) -> Answer {
        answer(observer::answer::host(name))
    }

    /// The answer to a question about this path where the kernel refused a look or a read. The recorder has the rule for what that comes
    /// to, so the two give one answer.
    pub fn refused(question: &Question, at: &Path) -> Answer {
        use observer::answer::{dir, file, link, stat};
        let at = at.as_os_str().as_encoded_bytes();
        answer(match question {
            Question::File(_) => file(at, &stat(at, true)),
            Question::Link(_) => link(at, &stat(at, false)),
            Question::Dir(_) => dir(at, &[]),
            Question::DirWithout(_, names) | Question::OthersIn(_, names) => {
                dir(at, &names.iter().map(|name| name.as_bytes().to_vec()).collect::<Vec<_>>())
            }
            _ => Got::Unknown,
        })
    }

    struct Recorder(Watch);

    impl Start for Recorder {
        fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
            let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
            let handed = handover(&self.0, command, root)?;
            let Watch { given, environment: of_work, accepted, stamps, results, errors_into_output, .. } = &self.0;
            let environment = match of_work {
                Some(of_work) => {
                    let mut all: Vec<(OsString, OsString)> =
                        of_work.iter().map(|(name, value)| (OsString::from(name), value.clone())).collect();
                    all.sort_unstable();
                    all
                }
                None => environment(Some(given), &handed.root),
            };
            let of_client = of_work.is_some();
            let variables = if of_client { Answer::Unknown } else { super::variables(&environment) };
            let mut born = vec![(Question::Variables(()), variables)];
            let word = format!("{PLUG_IN}: its arguments");
            born.push(if accepts(accepted, &word) {
                (Question::Accepted(word), Answer::Found(ACCEPTED.to_owned()))
            } else {
                (Question::Arguments(()), arguments(command))
            });
            // All that the program gets is from what it was handed, and nothing beside it.
            let settings = Settings {
                root: handed.root.clone(),
                results: results.clone(),
                variables: handed.variables.clone(),
                accepted: handed.accepted.clone(),
                mark: handed.mark.clone().map(PathBuf::from),
                known: Arc::new(stamps.files.values().filter_map(known).collect()),
                once: Arc::new(stamps.once.values().map(once).collect()),
                errors_into_output: *errors_into_output,
                ..Settings::default()
            };
            let process =
                observer::start(&handed.command, &settings.root, &handed.environment, &settings, true).on(program)?;
            Ok(Box::new(Watched { process, born, of_client, hears: Vec::new() }))
        }
    }

    /// A digest as the recorder keeps it, where the content is known.
    fn known(known: &Known) -> Option<(observer::answer::Stamp, String)> {
        Some(as_the_recorder(&known.stamp, known.content.as_ref()?))
    }

    fn as_the_recorder(stamp: &Stamp, content: &str) -> (observer::answer::Stamp, String) {
        let Stamp { file: (dev, ino), size, changed: ctime, modified: mtime, .. } = *stamp;
        let sum = content.strip_suffix(" x").unwrap_or(content).to_owned();
        (observer::answer::Stamp { dev, ino, size: size.cast_signed(), mtime, ctime }, sum)
    }

    /// The same of one that was read once.
    fn once(once: &ReadOnce) -> (observer::answer::Stamp, (String, i64)) {
        let (stamp, sum) = as_the_recorder(&once.stamp, &once.content);
        (stamp, (sum, i64::try_from(once.at).unwrap_or(i64::MAX)))
    }

    struct Watched {
        process: observer::Watched,
        /// What the first process got from the engine and what no recorder can see it use. It counts for every unit.
        born: Vec<(Question, Answer)>,
        /// Whether the client gave it an environment of its own ([`Watch::environment`]).
        of_client: bool,
        /// The variables of which the program hears itself who reads them.
        hears: Vec<String>,
    }

    impl Started for Watched {
        fn pipes(&mut self) -> Option<Pipes> {
            let (to, from) = self.process.pipes()?;
            Some((Box::new(to), Box::new(from)))
        }

        fn greeted(&mut self, places: Vec<(String, String)>, hears: Vec<String>) {
            self.process.places(places.into_iter().map(|(name, at)| (name, at.into_bytes())).collect());
            self.hears = hears;
        }

        fn is_marked(&mut self, unit: &str) -> bool {
            self.process.is_marked(unit)
        }

        fn at_start(&mut self, unit: &str, files: &[PathBuf]) -> Vec<String> {
            self.process.at_start(unit, files)
        }

        fn unchanged(&mut self, unit: &str, files: &[PathBuf]) -> Vec<String> {
            self.process.unchanged(unit, files)
        }

        fn used_by(&mut self, unit: &str, files: &[PathBuf], programs: &[PathBuf]) -> Vec<String> {
            self.process.used_by(unit, files, programs)
        }

        fn looked_at(&mut self, unit: &str, files: &[PathBuf]) -> bool {
            self.process.looked_at(unit, files)
        }

        fn missed(&mut self, unit: &str, files: &[PathBuf], but: &[PathBuf]) -> Vec<String> {
            self.process.missed(unit, files, but)
        }

        fn seen(&mut self, unit: &str, made: &[PathBuf], parts: &[PathBuf]) -> Option<Seen> {
            let seen = self.process.seen(unit, made, parts);
            let missing = seen.missing();
            let kind = ["moved".to_owned()];
            let moved = seen.gaps.iter().chain(&seen.accepted).any(|gap| accepts(&kind, gap));
            let mut own = self.facts(seen.asked);
            own.extend(self.born.iter().cloned());
            let accepted = |what| (Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()));
            own.extend(seen.accepted.into_iter().map(accepted));
            let lists = seen.shared.into_iter().map(|(name, used)| (name, self.facts(used))).collect();
            let mut stamps = Stamps::default();
            for one in self.process.read_now() {
                let observer::answer::Stamp { dev, ino, size, mtime, ctime } = one.stamp;
                let (file, size) = ((dev, ino), size.unsigned_abs());
                let stamp = Stamp { file, size, mode: one.mode, changed: ctime, modified: mtime };
                match one.first {
                    None => drop(stamps.files.insert(one.path, Known::content(stamp, one.content))),
                    Some(at) => {
                        let once = ReadOnce { stamp, content: one.content, at: at.unsigned_abs() };
                        stamps.once.insert(one.path, once);
                    }
                }
            }
            let real = |(path, at): (Vec<u8>, u64)| {
                (PathBuf::from(<OsString as std::os::unix::ffi::OsStringExt>::from_vec(path)), at)
            };
            let changed_at = seen.changed_at.into_iter().map(real).collect();
            let (names, knows_root) = (seen.names, seen.knows_root);
            Some(Seen { own, lists, names, missing, moved, stamps, knows_root, changed_at })
        }

        fn whole(&mut self, parts: &[PathBuf]) -> Option<Seen> {
            let seen = self.process.whole(parts);
            let missing = seen.missing();
            let kind = ["moved".to_owned()];
            let moved = seen.gaps.iter().chain(&seen.accepted).any(|gap| accepts(&kind, gap));
            let mut own = self.facts(seen.asked);
            own.extend(self.born.iter().filter(|(question, _)| *question == Question::Variables(())).cloned());
            let accepted = |what| (Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()));
            own.extend(seen.accepted.into_iter().map(accepted));
            let lists = seen.shared.into_iter().map(|(name, used)| (name, self.facts(used))).collect();
            let (names, knows_root) = (seen.names, seen.knows_root);
            Some(Seen {
                own,
                lists,
                names,
                missing,
                moved,
                stamps: Stamps::default(),
                knows_root,
                changed_at: Vec::new(),
            })
        }

        fn beside(&mut self) -> Vec<(Question, Answer)> {
            let beside = self.process.beside();
            self.facts(beside)
        }

        fn kill(&mut self) {
            self.process.kill();
        }

        fn wait(&mut self) -> Result<Option<String>> {
            let code = self.process.wait().on("its end")?;
            Ok((code != 0).then(|| format!("exit status: {code}")))
        }
    }

    impl Watched {
        /// The questions for these uses. A unit knows a place once, however often it was told.
        fn facts(&self, used: Vec<(Ask, Got)>) -> Vec<(Question, Answer)> {
            let mut places = BTreeSet::new();
            let is_heard = |ask: &Ask| matches!(ask, Ask::Told(name, _) if self.hears.contains(name));
            let known = |(ask, got): (Ask, Got)| match question(ask) {
                asked @ Question::Variable(_) if self.of_client => (asked, Answer::Unknown),
                asked => (asked, answer(got)),
            };
            let all = used.into_iter().filter(|(ask, _)| !is_heard(ask)).map(known);
            all.filter(|(question, _)| match question {
                Question::Place(name) => places.insert(name.clone()),
                _ => true,
            })
            .collect()
        }
    }

    fn question(ask: Ask) -> Question {
        match ask {
            Ask::File(path) => Question::File(path),
            Ask::Link(path) => Question::Link(path),
            Ask::Dir(path, without) if without.is_empty() => Question::Dir(path),
            Ask::Dir(path, without) => Question::DirWithout(path, without),
            Ask::Variable(name) => Question::Variable(name),
            Ask::Others(path, own) => Question::OthersIn(path, own),
            Ask::May(path, what) => Question::May(path, what),
            Ask::Host(name) => Question::Host(name),
            Ask::Place(name) | Ask::Told(_, name) => Question::Place(name),
        }
    }

    fn answer(got: Got) -> Answer {
        match got {
            Got::Found(text) => Answer::Found(text),
            Got::Absent => Answer::Absent,
            Got::Unknown => Answer::Unknown,
        }
    }
}

/// The kind of what a client accepts where it takes the word of the plug-in in place of what the engine saw.
pub const PLUG_IN: &str = "plug-in";

/// The answer to [`Question::Accepted`] while the client accepts it.
pub const ACCEPTED: &str = "accepted";

/// Starts programs under the general recorder. It fails on a machine that has none.
pub fn recorder(watch: Watch) -> Result<Box<dyn Start>> {
    watched::recorder(watch)
}

/// Today's answer to [`Question::May`].
pub fn may(path: &Path, what: &str) -> Answer {
    watched::may(path, what)
}

/// Today's answer to [`Question::Host`].
pub fn host(name: &str) -> Answer {
    watched::host(name)
}

/// The answer to a question about a path where the kernel refused the look or the read, as the recorder gives it.
pub(crate) fn refused(question: &Question, at: &Path) -> Answer {
    watched::refused(question, at)
}

/// What the recorder of now hears and an earlier one could miss, each with a name.
pub(crate) const RECORDER_HEARS: &[(&str, &str)] = watched::ABILITIES;

/// What no record holds, whatever the unit used, so a keep says nothing of it. Where the engine saw the run, that is what no
/// recorder sees. The rest follows from how the engine answers for a path. An edit of an output before the `ran` line is so
/// for each record ([`crate::clock`]).
pub fn never_compared(observed_by: Option<Observer>) -> Vec<&'static str> {
    let seen: &[&str] = match observed_by {
        Some(Observer::Engine) => watched::NEVER_SEEN,
        Some(Observer::User) => &["what a run would use beside what the unit names, since nobody ran it"],
        _ => &[
            "permission bits other than execute, and the owner, of a path",
            "the time of a file whose content is the same, and the time of a directory",
            "where the project is, if no question names it and no output has it in its bytes",
        ],
    };
    seen.iter().copied().chain([OUTPUT_EDITED]).collect()
}

/// What each record says of an edit of an output before the `ran` line of its unit.
pub const OUTPUT_EDITED: &str = "an edit of an output while its own unit runs, which is taken as the unit's result";

#[cfg(test)]
pub(crate) mod tests {
    use super::below;
    use std::process::{Command, Stdio};

    thread_local! {
        /// Whether the system tells this thread nothing about who writes to a file, as of a file of another user.
        pub static NOBODY_TELLS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
        /// What [`super::nobody_stands_after`] gives in this thread, where a test says it.
        pub static NOBODY_STANDS: std::cell::Cell<Option<Option<i64>>> = const { std::cell::Cell::new(None) };
    }

    /// The kernel cuts the name of a program at 15 bytes, here in the middle of the last letter. The process has to be found all the
    /// same, or it goes on once its plug-in was stopped.
    #[test]
    fn a_process_whose_name_ends_in_half_a_letter_is_below_its_parent() {
        let dir = std::env::temp_dir().join(format!("incremental-half-a-letter-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let name = dir.join("aaaaaaaaaaaaaaü");
        std::os::unix::fs::symlink("/bin/sh", &name).unwrap();
        let mut child = Command::new(&name).args(["-c", "read x"]).stdin(Stdio::piped()).spawn().unwrap();
        let found = below(std::process::id());
        drop(child.stdin.take());
        child.wait().unwrap();
        std::fs::remove_dir_all(&dir).unwrap();
        assert!(found.contains(&child.id()), "{} is not among {found:?}", child.id());
    }

    /// The engine answers for a variable from its own process. A record of work that got its environment from the client must not hold
    /// by that answer, also where both have the same value now.
    #[cfg(all(target_os = "linux", target_arch = "x86_64"))]
    #[test]
    fn no_variable_of_an_environment_that_the_client_gave_has_an_answer() {
        use super::{Watch, recorder};
        use crate::message::{Answer, Question};
        use std::ffi::OsString;
        let root = std::env::temp_dir().join(format!("incremental-environment-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        // The first shell comes before the unit and counts for each one, and the second one is the unit's.
        let line = r#"[ -e "$INCREMENTAL_MARK/begin/one" ]; /bin/sh -c :; [ -e "$INCREMENTAL_MARK/end/one" ]; true"#;
        let command: Vec<OsString> = ["/bin/sh", "-c", line].iter().map(OsString::from).collect();
        let path = std::env::var_os("PATH").unwrap();
        for (environment, is_known) in [(None, true), (Some(vec![("PATH".to_owned(), path)]), false)] {
            let watch = Watch { given: vec!["PATH".to_owned()], environment, ..Watch::default() };
            let mut process = recorder(watch).unwrap().start(&command, &root).unwrap();
            assert_eq!(process.wait().unwrap(), None, "the work failed");
            let (beside, seen) = (process.beside(), process.seen("one", &[], &[]).expect("the recorder saw the work"));
            let all = seen.own.into_iter().chain(seen.lists.into_iter().flat_map(|(_, used)| used)).chain(beside);
            let about = |question: &Question| matches!(question, Question::Variable(_) | Question::Variables(()));
            let all: Vec<_> = all.filter(|(question, _)| about(question)).collect();
            assert!(all.iter().any(|(question, _)| matches!(question, Question::Variable(_))), "{all:?}");
            assert!(all.iter().any(|(question, _)| *question == Question::Variables(())), "{all:?}");
            assert!(all.iter().all(|(_, answer)| (*answer != Answer::Unknown) == is_known), "{is_known}: {all:?}");
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// A client that starts one piece of work by itself, and no plug-in that marks units, says where the results are
    /// ([`Watch::results`]). Without that the work's own output is an input of it, and nothing that makes it again can
    /// ever be kept.
    #[cfg(all(target_os = "linux", target_arch = "x86_64"))]
    #[test]
    fn what_the_work_wrote_where_the_results_are_is_no_input() {
        use super::{Watch, recorder};
        use crate::message::Question;
        use std::ffi::OsString;
        use std::path::PathBuf;
        let root = std::env::temp_dir().join(format!("incremental-results-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        std::fs::create_dir_all(root.join("out")).unwrap();
        std::fs::write(root.join("in.txt"), "one").unwrap();
        let work = "cat in.txt > out/made.txt; cat out/made.txt > /dev/null";
        let command: Vec<OsString> = ["/bin/sh", "-c", work].iter().map(OsString::from).collect();
        let asked = |results: Vec<PathBuf>| {
            let watch = Watch { given: vec!["PATH".to_owned()], results, ..Watch::default() };
            let mut starter = recorder(watch).unwrap();
            let mut process = starter.start(&command, &root).unwrap();
            assert_eq!(process.wait().unwrap(), None, "the work failed");
            let seen = process.seen("one", &[], &[]).expect("the recorder saw the work");
            let all = seen.own.into_iter().chain(seen.lists.into_iter().flat_map(|(_, used)| used));
            let named = |question: Question| match question {
                Question::File(path) | Question::Link(path) | Question::Dir(path) | Question::May(path, _) => {
                    Some(path)
                }
                _ => None,
            };
            all.filter_map(|(question, _)| named(question)).collect::<Vec<String>>()
        };
        let told = asked(vec![root.join("out")]);
        assert!(told.iter().any(|path| path == "in.txt"), "it read in.txt: {told:?}");
        assert!(!told.iter().any(|path| path.starts_with("out/")), "it wrote out/made.txt itself: {told:?}");
        // The control: the same work, and nobody said where its results are.
        let untold = asked(Vec::new());
        assert!(untold.iter().any(|path| path == "out/made.txt"), "then it is an input: {untold:?}");
    }
}
