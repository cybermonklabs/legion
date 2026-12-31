//! Starts a plug-in, watched or not.
//!
//! If a run is watched is a setting of each run, because watching costs time. [`Plain`] starts a program and sees nothing.
//! [`recorder`] starts it under the general recorder, which says for each unit what its processes used.

use crate::message::{Answer, Observer, Question};
use crate::reason::Missing;
use crate::world::{Stamps, digest};
use crate::{Error, On, Result};
use std::ffi::OsString;
use std::fs::File;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::sync::Arc;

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
    /// The program has the session of this process, with its terminal, for one that asks somebody or draws. Else it has none: it is in a
    /// session of its own, and what it writes to its errors goes through this process ([`Errors`](crate::errors::Errors)). So what it
    /// makes is the same at a prompt and where no terminal is, and a record of it says of the terminal that there is none.
    pub terminal: bool,
    /// The lock of the project ([`World::lock`](crate::world::World::lock)). It is held as long as anything of the program is there, so
    /// that the next engine does not begin beside what a killed one left, which has two seconds to tidy up.
    pub lock: Option<Arc<File>>,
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
    pub missing: Option<Missing>,
    /// Whether something at a path that it used was another thing before it ended, so that nobody knows which it saw.
    pub moved: bool,
    /// The digests of the files that it had to read since the last unit.
    pub stamps: Stamps,
    /// The programs, each by the real path of its file, that learned where the root is: each is why the record asks
    /// [`Question::Place`] of the root. A client that knows what one of them does with that can judge whether the result
    /// holds in another checkout.
    pub knows_root: std::collections::BTreeSet<String>,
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
    /// Hands on what it wrote to its errors until now, where that goes through this process. It is to be said before the next word of
    /// the program is taken, so that the two stay in the order in which they came.
    fn hand_on_errors(&mut self) {}
    /// Ends it and all that it started, also what left it. Where there is no recorder at all it is what is still below it.
    fn kill(&mut self);
    /// Asks it and all that it started to end, as Ctrl-C at a terminal does, and ends what is still there two seconds later.
    fn interrupt(&mut self) {
        self.kill();
    }
    /// Waits until it ends. Gives how it failed, or `None` where it did not.
    fn wait(&mut self) -> Result<Option<String>>;
    /// Why it ended though it did not do so itself, where somebody killed the process that watches over it and so ended both.
    fn lost(&mut self) -> Option<String> {
        None
    }
}

/// Whether somebody has this file open for writing, or mapped so. Fails where nobody can tell.
pub fn is_open_for_writing(file: &std::fs::File) -> std::result::Result<bool, i32> {
    #[cfg(test)]
    if tests::NOBODY_TELLS.get() {
        return Err(libc::EACCES);
    }
    watched::is_open_for_writing(file)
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

/// Starts a program and does not watch it. It starts and ends as one that is watched.
#[derive(Default)]
pub struct Plain {
    /// The variables that it is given beside `PATH`, or `None` where it gets all that this process has.
    pub given: Option<Vec<String>>,
    /// Whether it has the terminal of this process ([`Watch::terminal`]).
    pub terminal: bool,
    /// The lock of the project ([`Watch::lock`]).
    pub lock: Option<Arc<File>>,
}

impl Start for Plain {
    fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
        let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
        let root = root.canonicalize().on(root.display())?;
        watched::plain(command, &root, &environment(self.given.as_deref(), &root), self).on(program)
    }
}

#[cfg(not(all(target_os = "linux", target_arch = "x86_64")))]
mod watched {
    use super::*;
    use crate::errors::Errors;
    use std::os::unix::process::CommandExt;
    use std::process::{Child, Command, Stdio};

    pub fn recorder(_: Watch) -> Result<Box<dyn Start>> {
        Err(Error::new("a run can only be watched on Linux with an x86-64 processor"))
    }

    struct Unwatched {
        process: Child,
        errors: Option<Errors>,
        /// Whether it is the first of a session of its own, and so of a group.
        leads: bool,
    }

    /// Starts a program that nobody watches. Nothing sees to its end where this process is killed.
    pub fn plain(
        command: &[OsString],
        root: &Path,
        environment: &[(OsString, OsString)],
        how: &Plain,
    ) -> std::io::Result<Box<dyn Started>> {
        let mut start = Command::new(&command[0]);
        start.args(&command[1..]).env_clear().envs(environment.iter().map(|(name, value)| (name, value)));
        start.current_dir(root).stdin(Stdio::piped()).stdout(Stdio::piped());
        if !how.terminal {
            let own = || if unsafe { libc::setsid() } < 0 { Err(std::io::Error::last_os_error()) } else { Ok(()) };
            // SAFETY: that is one call of the kernel.
            unsafe { start.stderr(Stdio::piped()).pre_exec(own) };
        }
        let mut process = start.spawn()?;
        let errors = process.stderr.take().map(|from| Errors::hand_on(std::os::fd::OwnedFd::from(from).into()));
        Ok(Box::new(Unwatched { process, errors: errors.transpose()?, leads: !how.terminal }))
    }

    impl Started for Unwatched {
        fn pipes(&mut self) -> Option<Pipes> {
            let (to, from) = self.process.stdin.take().zip(self.process.stdout.take())?;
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

        fn hand_on_errors(&mut self) {
            self.errors.as_ref().map(Errors::now);
        }

        fn kill(&mut self) {
            // First all that it started, while each is still below it: a worker that it kept would hold on to what the program
            // had, as a lock, and a new start of the program would wait for that.
            kill_below(self.process.id());
            if self.leads {
                unsafe { libc::kill(-self.process.id().cast_signed(), libc::SIGKILL) };
            }
            let _ = self.process.kill();
            let _ = self.process.wait();
            self.hand_on_errors();
        }

        fn wait(&mut self) -> Result<Option<String>> {
            let status = self.process.wait().on("its end")?;
            self.hand_on_errors();
            Ok((!status.success()).then(|| status.to_string()))
        }
    }

    /// Kills each process below this one. Each is first stopped, so that none starts another one while this looks for them.
    /// What escapes it: a process that left the tree before, as its parent ended and init took it in (a daemon that forked
    /// twice), and all of them where there is no `/proc`.
    fn kill_below(pid: u32) {
        let send = |signal, pids: &[u32]| {
            pids.iter().for_each(|pid| _ = unsafe { libc::kill(pid.cast_signed(), signal) });
        };
        let mut all: Vec<u32> = Vec::new();
        for _ in 0..100 {
            let new: Vec<u32> = below(pid).into_iter().filter(|one| !all.contains(one)).collect();
            if new.is_empty() {
                break;
            }
            send(libc::SIGSTOP, &new);
            all.extend(new);
        }
        send(libc::SIGKILL, &all);
    }

    /// The processes below this one now, as `/proc` has them.
    fn below(pid: u32) -> Vec<u32> {
        let parent_of = |entry: std::fs::DirEntry| -> Option<(u32, u32)> {
            let child = entry.file_name().to_str()?.parse().ok()?;
            // The name of the program stands in brackets and may hold anything, also what is no text: the kernel cuts it at 15 bytes,
            // in the middle of a letter too. The parent is the second field after it.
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

    pub fn may(_: &std::path::Path, _: &str) -> Answer {
        Answer::Unknown
    }

    pub fn host(_: &str) -> Answer {
        Answer::Unknown
    }

    pub fn is_open_for_writing(_: &std::fs::File) -> std::result::Result<bool, i32> {
        Err(libc::ENOSYS)
    }

    pub fn tells(_: &std::path::Path, _: (i64, i64)) -> Option<bool> {
        None
    }

    pub fn read_link(path: &std::path::Path) -> std::io::Result<std::path::PathBuf> {
        std::fs::read_link(path)
    }

    pub const NEVER_SEEN: &[&str] = &[];

    #[cfg(test)]
    mod tests {
        use super::*;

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
    }
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
mod watched {
    use super::*;
    use crate::errors::Errors;
    use crate::reason::Gap;
    use crate::world::{Known, Stamp};
    use observer::{Ask, Got, Settings};
    use std::collections::BTreeSet;
    use std::sync::Arc;

    pub use observer::NEVER_SEEN;
    pub use observer::answer::is_open_for_writing;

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

    struct Unwatched {
        process: observer::Unwatched,
        errors: Option<Errors>,
    }

    /// Starts a program that nobody watches.
    pub fn plain(
        command: &[OsString],
        root: &Path,
        environment: &[(OsString, OsString)],
        how: &Plain,
    ) -> std::io::Result<Box<dyn Started>> {
        let mut process = observer::start_unwatched(command, root, environment, how.terminal, how.lock.as_deref())?;
        let errors = process.errors().map(Errors::hand_on).transpose()?;
        Ok(Box::new(Unwatched { process, errors }))
    }

    /// What to say of a work that somebody ended so. One that left something that nobody may end did end itself.
    fn killed(lost: Option<observer::Lost>) -> Option<String> {
        lost.filter(|lost| *lost == observer::Lost::Killed).map(|lost| lost.to_string())
    }

    impl Started for Unwatched {
        fn pipes(&mut self) -> Option<Pipes> {
            let (to, from) = self.process.pipes()?;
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

        fn hand_on_errors(&mut self) {
            self.errors.as_ref().map(Errors::now);
        }

        fn kill(&mut self) {
            self.process.kill();
            self.hand_on_errors();
        }

        fn interrupt(&mut self) {
            self.process.interrupt();
            self.hand_on_errors();
        }

        fn wait(&mut self) -> Result<Option<String>> {
            let code = self.process.wait();
            self.hand_on_errors();
            Ok(self.lost().or_else(|| (code != 0).then(|| format!("exit status: {code}"))))
        }

        fn lost(&mut self) -> Option<String> {
            killed(self.process.lost())
        }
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

    struct Recorder(Watch);

    /// Why the record of a unit may not be used. A race has a kind of its own, whatever else is missing: by that the next run knows that
    /// nothing may run beside this unit.
    fn missing(seen: &observer::Seen) -> Option<Missing> {
        let why = seen.missing()?;
        let gap = seen.raced.split_first().map_or(Gap::Said, |(first, more)| {
            let others: BTreeSet<&String> =
                more.iter().map(|one| &one.unit).filter(|unit| **unit != first.unit).collect();
            Gap::Raced {
                path: first.path.clone(),
                unit: first.unit.clone(),
                others: others.into_iter().cloned().collect(),
            }
        });
        Some(Missing::new(gap, why))
    }

    impl Start for Recorder {
        fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
            let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
            let handed = handover(&self.0, command, root)?;
            let Watch {
                given,
                environment: of_work,
                accepted,
                stamps,
                results,
                errors_into_output,
                terminal,
                lock,
                ..
            } = &self.0;
            let environment = match of_work {
                Some(of_work) => {
                    let mut all: Vec<(OsString, OsString)> =
                        of_work.iter().map(|(name, value)| (OsString::from(name), value.clone())).collect();
                    all.sort_unstable();
                    all
                }
                None => environment(Some(given), &handed.root),
            };
            let mut born = vec![(Question::Variables(()), super::variables(&environment))];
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
                errors_into_output: *errors_into_output,
                terminal: *terminal,
                lock: lock.clone(),
                ..Settings::default()
            };
            let mut process =
                observer::start(&handed.command, &settings.root, &handed.environment, &settings, true).on(&program)?;
            let errors = process.errors().map(Errors::hand_on).transpose().on(program)?;
            Ok(Box::new(Watched { process, errors, born, hears: Vec::new() }))
        }
    }

    /// A digest as the recorder keeps it, where the content is known.
    fn known(known: &Known) -> Option<(observer::answer::Stamp, String)> {
        let content = known.content.as_ref()?;
        let Stamp { file: (dev, ino), size, changed: ctime, modified: mtime, .. } = known.stamp;
        let sum = content.strip_suffix(" x").unwrap_or(content).to_owned();
        Some((observer::answer::Stamp { dev, ino, size: size.cast_signed(), mtime, ctime }, sum))
    }

    struct Watched {
        process: observer::Watched,
        errors: Option<Errors>,
        /// What the first process got from the engine and what no recorder can see it use. It counts for every unit.
        born: Vec<(Question, Answer)>,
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
            let missing = missing(&seen);
            let kind = ["moved".to_owned()];
            let moved = seen.gaps.iter().chain(&seen.accepted).any(|gap| accepts(&kind, gap));
            let mut own = facts(seen.asked, &self.hears);
            own.extend(self.born.iter().cloned());
            let accepted = |what| (Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()));
            own.extend(seen.accepted.into_iter().map(accepted));
            let lists = seen.shared.into_iter().map(|(name, used)| (name, facts(used, &self.hears))).collect();
            let stamps = self.process.read_now().into_iter().map(|one| {
                let observer::answer::Stamp { dev, ino, size, mtime, ctime } = one.stamp;
                let (file, size) = ((dev, ino), size.unsigned_abs());
                let stamp = Stamp { file, size, mode: one.mode, changed: ctime, modified: mtime };
                (one.path, Known::content(stamp, one.content))
            });
            let stamps = Stamps { files: stamps.collect(), ..Stamps::default() };
            Some(Seen { own, lists, names: seen.names, missing, moved, stamps, knows_root: seen.knows_root })
        }

        fn whole(&mut self, parts: &[PathBuf]) -> Option<Seen> {
            let seen = self.process.whole(parts);
            let missing = missing(&seen);
            let kind = ["moved".to_owned()];
            let moved = seen.gaps.iter().chain(&seen.accepted).any(|gap| accepts(&kind, gap));
            let mut own = facts(seen.asked, &self.hears);
            own.extend(self.born.iter().filter(|(question, _)| *question == Question::Variables(())).cloned());
            let accepted = |what| (Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()));
            own.extend(seen.accepted.into_iter().map(accepted));
            let lists = seen.shared.into_iter().map(|(name, used)| (name, facts(used, &self.hears))).collect();
            let (names, knows_root) = (seen.names, seen.knows_root);
            Some(Seen { own, lists, names, missing, moved, stamps: Stamps::default(), knows_root })
        }

        fn beside(&mut self) -> Vec<(Question, Answer)> {
            facts(self.process.beside(), &self.hears)
        }

        fn hand_on_errors(&mut self) {
            self.errors.as_ref().map(Errors::now);
        }

        fn kill(&mut self) {
            self.process.kill();
            self.hand_on_errors();
        }

        fn interrupt(&mut self) {
            self.process.interrupt();
            self.hand_on_errors();
        }

        fn wait(&mut self) -> Result<Option<String>> {
            let code = self.process.wait().on("its end")?;
            self.hand_on_errors();
            Ok(self.lost().or_else(|| (code != 0).then(|| format!("exit status: {code}"))))
        }

        fn lost(&mut self) -> Option<String> {
            killed(self.process.lost())
        }
    }

    /// The questions for these uses. A unit knows a place once, however often it was told.
    fn facts(used: Vec<(Ask, Got)>, hears: &[String]) -> Vec<(Question, Answer)> {
        let mut places = BTreeSet::new();
        let is_heard = |ask: &Ask| matches!(ask, Ask::Told(name, _) if hears.contains(name));
        let all = used.into_iter().filter(|(ask, _)| !is_heard(ask)).map(|(ask, got)| (question(ask), answer(got)));
        all.filter(|(question, _)| match question {
            Question::Place(name) => places.insert(name.clone()),
            _ => true,
        })
        .collect()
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
    thread_local! {
        /// Whether the system tells this thread nothing about who writes to a file, as of a file of another user.
        pub static NOBODY_TELLS: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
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
