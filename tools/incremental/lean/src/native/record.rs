//! What the recorder saw of one native step, as the engine reads it ([`incremental::plugin::watched`]), the same reading as
//! for a run under `--watch`. Five things are done to it here, and nothing else:
//!
//! - what the plug-in hands the tool goes out: its arguments and its variables. The step's identity holds them, and the
//!   engine answers such a question for the plug-in's own process, not for the step's tool;
//! - the question where the root is goes out where only the C tools whose use of it is known learned where the root is,
//!   and the output does not hold it ([`Record::is_free`]). Else the step's record holds in this checkout alone;
//! - what the C tools ask about the machine and write nothing of is accepted ([`BESIDE`]), where no other program ran in
//!   the step: then it is not compared, and the record says so by its name;
//! - what lies outside the project goes into one list, named by its content, which the engine looks at once for all the
//!   steps that read the same: the toolchain, the compiler's own programs and headers. Of the 529 steps of a large
//!   project each asks about 400 questions, nearly all of them of that kind;
//! - the rest is the step's own: its sources and headers in the project, and the scratch files of its tool, whose names
//!   are new in each run.

use incremental::message::{Answer, Question};
use incremental::reason::Missing;
use incremental::start::{ACCEPTED, Pipes, Seen, Started};
use incremental::world::digest;
use std::collections::{BTreeSet, HashSet};
use std::path::{Path, PathBuf};

/// The programs of C tools whose use of the current directory is known: the compiler proper, the assembler and the
/// linkers. Each writes it into its output as it is, or not at all (`DW_AT_comp_dir` of `-g`), so a look at the output
/// says whether the result holds in another checkout. A name may have a target before it (`x86_64-linux-gnu-ld.bfd`).
const KNOWN: [&str; 8] = ["cc1", "cc1plus", "as", "collect2", "ld.bfd", "ld.gold", "ld.lld", "lld"];

/// The drivers, which hand the directory and the paths to the programs of [`KNOWN`] and write no output of their own. A
/// name may have a target before it and a version after it (`x86_64-linux-gnu-gcc-16`, `clang-19`).
///
/// This is judged by the name of the program that ran, by its real path: a script called `cc` runs as its shell, and a
/// wrapper such as `ccache` under the name `cc` runs as `ccache`, and both bind the step. A compiled program that somebody
/// names like one of these, and that writes where it runs into its output in another form than the path as it is, is not
/// noticed.
const DRIVERS: [&str; 6] = ["gcc", "cc", "g++", "c++", "clang", "clang++"];

/// The other programs of a C compiler for which a driver or its linker looks, and which can run in a step: gcc looks for the first
/// three at each link. The record says of a program that is only looked for what it says of one that ran.
const HELPERS: [&str; 4] = ["nm", "strip", "lto-wrapper", "lto1"];

/// What the C tools ask about the machine and about who starts them, and write nothing of into their output: how much memory
/// there is, the limits of the process, who runs them and with which mask of rights, whether their errors go to a terminal, and how
/// many processors they may use. Each was changed alone, and no byte of the objects and links of a large project was another one.
/// The names are those of the recorder (`{"host": "memory"}`). What a processor can do is not among them, nor are the names of the
/// machine and of its system.
pub const BESIDE: [&str; 5] = ["memory", "limits", "identity", "terminal", "cpus"];

/// What the engine has to accept, so that a record holds that says so.
pub fn accepted() -> Vec<String> {
    BESIDE.iter().map(|one| format!("host: {one}")).collect()
}

/// Whether the file name of a program is one of these, with a target before it or none.
fn is_of(name: &str, list: &[&str]) -> bool {
    list.contains(&name) || name.rsplit_once('-').is_some_and(|(_, tail)| list.contains(&tail))
}

/// Whether the file name of a program is one of [`KNOWN`] or of [`DRIVERS`].
fn is_known_name(name: &str) -> bool {
    let is_version = |text: &str| {
        text.starts_with(|c: char| c.is_ascii_digit()) && text.bytes().all(|b| b.is_ascii_digit() || b == b'.')
    };
    let without_version = name.rsplit_once('-').filter(|(_, tail)| is_version(tail)).map(|(head, _)| head);
    is_of(name, &KNOWN) || is_of(name, &DRIVERS) || without_version.is_some_and(|head| is_of(head, &DRIVERS))
}

/// The record of one step, and what it names, for the look at the output and the cross-check with the tool's own list.
pub struct Record {
    process: Box<dyn Started>,
    root: PathBuf,
    /// The directory of the tool's scratch files, whose names are new in each run.
    scratch: String,
    /// The step's output, where it lies now.
    output: PathBuf,
    /// Where the C tools of the step are installed ([`super::installed`]), where that could be found.
    installed: Option<PathBuf>,
    /// Whether an argument of the step hides a path in its output from a look for it (`-gz`, `-flto`).
    hides: bool,
    /// Those of [`BESIDE`] that don't count where only C tools ran ([`super::beside`]).
    beside: Vec<&'static str>,
    /// A planted fault: each question whose path holds this text is left out of the record (feature `unseen`).
    unseen: Option<String>,
    /// Each path that a question of the record names, each `..` taken back as in the tool's own list
    /// ([`super::reads::name_of`]): the recorder keeps a `..` (`lib/gcc/x86_64-linux-gnu/16/../../../crti.o`), and a list
    /// takes it back.
    pub names: HashSet<String>,
    /// Each file of the project that the step read, by its path from the root.
    pub read: Vec<String>,
    /// Why the step's result holds in this checkout alone, where a program of it learned where the root is.
    pub bound: Option<String>,
    /// The output's bytes, where the look for the root read them, for the look for paths after it
    /// ([`super::holds_a_path`]): a library can have hundreds of megabytes.
    pub bytes: Option<Vec<u8>>,
}

impl Record {
    /// What the recorder saw of a step in the project at `root`, which made `output`. `scratch` is where its tool writes
    /// what it throws away (`TMPDIR`, else `/tmp`), `installed` where its C tools are, and `hides` whether an argument
    /// hides a path in the output from a look for it ([`super::paths_of`]). `beside` has what its C tools ask of the machine and
    /// don't write ([`super::beside`]).
    pub fn new(
        process: Box<dyn Started>,
        root: &Path,
        scratch: &Path,
        output: &Path,
        installed: Option<PathBuf>,
        hides: bool,
        beside: Vec<&'static str>,
    ) -> Self {
        let unseen = if cfg!(feature = "unseen") { std::env::var("LEANPLUG_UNSEEN").ok() } else { None };
        Self {
            process,
            root: root.to_owned(),
            scratch: scratch.display().to_string(),
            output: output.to_owned(),
            installed,
            hides,
            beside,
            unseen,
            names: HashSet::new(),
            read: Vec::new(),
            bound: None,
            bytes: None,
        }
    }

    fn is_scratch(&self, path: &str) -> bool {
        path.strip_prefix(&self.scratch).is_some_and(|rest| rest.starts_with('/'))
    }

    /// Whether the step's result holds in another checkout, though these programs learned where the root is, or why not.
    /// It holds where each is a C tool of the step whose use of the current directory is known ([`KNOWN`], [`DRIVERS`]),
    /// by the real path of its file where the step's C tools are installed and outside the project, no argument hides a
    /// path in the output, and the output holds neither the root's path nor its real path. A script, a program of the
    /// project, or one beside the C tools that the step names binds the step to its checkout, whatever its name: it can
    /// use the directory without a trace of it in the output.
    fn is_free(&mut self, programs: &BTreeSet<String>) -> Result<(), String> {
        let Some(installed) = &self.installed else { return Err("where its C tools are is not known".into()) };
        let is_tool = |program: &&String| is_tool(installed, &self.root, Path::new(program));
        if let Some(other) = programs.iter().find(|program| !is_tool(program)) {
            return Err(format!(
                "{other} learned where the root is, and is no C tool of the step whose use of it is known"
            ));
        }
        if programs.is_empty() {
            return Err("no program of it is known to have learned where the root is".into());
        }
        if self.hides {
            return Err("an argument hides where the root is in its output from a look for it (-gz, -flto)".into());
        }
        let bytes = std::fs::read(&self.output).map_err(|error| format!("its output can not be read: {error}"))?;
        let real = self.root.canonicalize().unwrap_or_else(|_| self.root.clone());
        let holds = |root: &Path| memchr::memmem::find(&bytes, root.as_os_str().as_encoded_bytes()).is_some();
        let holds_root = holds(&self.root) || holds(&real);
        self.bytes = Some(bytes);
        if holds_root {
            return Err("its output holds where the root is".into());
        }
        Ok(())
    }

    /// Whether each program that ran in the step is one of its C tools ([`is_tool`], [`HELPERS`]). The record asks of each whether it
    /// may run, and what is in it. The loader with which the system starts a program does nothing of its own.
    fn ran_only_tools(&self, asked: &[(&Question, &Answer)]) -> bool {
        let Some(installed) = &self.installed else { return false };
        let is_read = |path: &String| {
            let is_it = |(question, answer): &&(&Question, &Answer)| {
                matches!(question, Question::File(one) if one == path)
                    && matches!(answer, Answer::Found(text) if text != "directory")
            };
            asked.iter().any(|one| is_it(&one))
        };
        let ran = asked.iter().filter_map(|(question, _)| match question {
            Question::May(path, right) if right == "run" && is_read(path) => Some(self.root.join(path)),
            _ => None,
        });
        let mut has_run = false;
        for file in ran {
            let Ok(real) = file.canonicalize() else { return false };
            let name = name_of(&real);
            let is_loader =
                !real.starts_with(&self.root) && ["ld-linux", "ld-musl"].iter().any(|one| name.starts_with(one));
            let is_helper = is_installed(installed, &self.root, &real) && is_of(name, &HELPERS);
            if !is_loader && !is_helper && !is_tool(installed, &self.root, &real) {
                return false;
            }
            has_run |= !is_loader;
        }
        has_run
    }
}

/// The file name of a program.
fn name_of(program: &Path) -> &str {
    program.file_name().and_then(|name| name.to_str()).unwrap_or_default()
}

/// Whether this program, by its real path, is where the step's C tools are, and outside the project.
fn is_installed(installed: &Path, root: &Path, program: &Path) -> bool {
    program.starts_with(installed) && !program.starts_with(root)
}

/// Whether this program, by its real path, is a C tool of the step with a known name.
fn is_tool(installed: &Path, root: &Path, program: &Path) -> bool {
    is_installed(installed, root, program) && is_known_name(name_of(program))
}

/// The path that a question names.
fn path_of(question: &Question) -> Option<&str> {
    match question {
        Question::File(path)
        | Question::Link(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::May(path, _)
        | Question::Tree(path) => Some(path),
        _ => None,
    }
}

/// What the plug-in handed the tool: the step's identity holds it ([`super::identity`]).
fn is_handed(question: &Question) -> bool {
    matches!(question, Question::Arguments(()) | Question::Variables(()) | Question::Variable(_))
}

impl Started for Record {
    fn pipes(&mut self) -> Option<Pipes> {
        self.process.pipes()
    }

    fn is_marked(&mut self, unit: &str) -> bool {
        self.process.is_marked(unit)
    }

    fn seen(&mut self, unit: &str, made: &[PathBuf], parts: &[PathBuf]) -> Option<Seen> {
        let Seen { own, lists, missing, moved, stamps, knows_root, .. } = self.process.seen(unit, made, parts)?;
        let is_free = self.is_free(&knows_root);
        let place = Question::Place(String::new());
        let asks_place =
            own.iter().chain(lists.iter().flat_map(|(_, used)| used)).any(|(question, _)| *question == place);
        self.bound = is_free.as_ref().err().filter(|_| asks_place).cloned();
        let is_free = is_free.is_ok();
        let all =
            own.iter().chain(lists.iter().flat_map(|(_, used)| used)).map(|(question, answer)| (question, answer));
        let beside = if self.ran_only_tools(&all.collect::<Vec<_>>()) { self.beside.clone() } else { Vec::new() };
        let (mut mine, mut outside) = (Vec::new(), Vec::new());
        for (question, answer) in own.into_iter().chain(lists.into_iter().flat_map(|(_, used)| used)) {
            if is_handed(&question) || (is_free && question == place) {
                continue;
            }
            let (question, answer) = match question {
                Question::Host(what) if beside.contains(&what.as_str()) => {
                    (Question::Accepted(format!("host: {what}")), Answer::Found(ACCEPTED.to_owned()))
                }
                _ => (question, answer),
            };
            let path = path_of(&question).map(str::to_owned);
            if let (Some(path), Some(unseen)) = (&path, &self.unseen)
                && path.contains(unseen.as_str())
            {
                continue;
            }
            if let Some(path) = &path {
                self.names.insert(super::reads::name_of(&self.root, path));
                let is_content = matches!(&answer, Answer::Found(text) if text != "directory");
                if !path.starts_with('/') && matches!(question, Question::File(_)) && is_content {
                    self.read.push(path.clone());
                }
            }
            match path {
                Some(path) if path.starts_with('/') && !self.is_scratch(&path) => outside.push((question, answer)),
                Some(_) => mine.push((question, answer)),
                // Where the root is, which a program of the step learned, is the step's alone.
                None if matches!(question, Question::Place(_)) => mine.push((question, answer)),
                None => outside.push((question, answer)),
            }
        }
        outside.sort_unstable();
        outside.dedup();
        let lists = if outside.is_empty() {
            Vec::new()
        } else {
            let text = serde_json::to_string(&outside).expect("questions are JSON");
            vec![(format!("native {}", digest(text.as_bytes())), outside)]
        };
        let names = lists.iter().map(|(name, _)| name.clone()).collect();
        let missing = missing.map(|Missing { gap, why }| {
            let why = format!("{unit}: the recorder did not see all that it did: {why}");
            Missing { gap, why }
        });
        Some(Seen { own: mine, lists, names, missing, moved, stamps, knows_root })
    }

    fn beside(&mut self) -> Vec<(Question, Answer)> {
        self.process.beside()
    }

    fn kill(&mut self) {
        self.process.kill();
    }

    fn wait(&mut self) -> incremental::Result<Option<String>> {
        self.process.wait()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use incremental::start::{Watch, recorder};

    /// The names of the compiler proper, the assembler, the linkers and the drivers, with a target before them, and a
    /// version after a driver; a name that only begins or ends like one is none, nor is a wrapper or a shell.
    #[test]
    fn the_tools_whose_use_of_the_directory_is_known() {
        let known = [
            "cc1",
            "cc1plus",
            "collect2",
            "x86_64-linux-gnu-as",
            "x86_64-linux-gnu-ld.bfd",
            "ld.lld",
            "cc",
            "gcc",
            "c++",
            "clang++",
            "clang-19",
            "g++-14",
            "x86_64-linux-gnu-gcc-16",
            "x86_64-linux-gnu-g++-16.2",
        ];
        for name in known {
            assert!(is_known_name(name), "{name}");
        }
        let others = [
            "dash",
            "sh",
            "ccache",
            "gcc-ar",
            "gcc-ar-16",
            "x86_64-linux-gnu-gcc-ranlib-16",
            "c++filt",
            "cc1-wrapper",
            "my-cc1x",
            "clang-tidy",
            "as-19",
            "gcc-",
            "gcc-x16",
        ];
        for name in others {
            assert!(!is_known_name(name), "{name}");
        }
    }

    /// A driver whose use of the directory is known asks where it is and starts a program with that in a variable. Nobody knows what
    /// the other one does with it, so the step holds in this checkout alone, also where its output says nothing of the root. The
    /// controls: a tool in its place that is known, and the same program with nothing of the root, for which the shell gives no `PWD`.
    #[test]
    fn a_step_whose_driver_hands_the_root_to_a_program_that_nobody_knows_is_bound() {
        let base = std::env::temp_dir().canonicalize().unwrap().join(format!("leanplug-handed-{}", std::process::id()));
        let (root, tools) = (base.join("project"), base.join("tools"));
        std::fs::create_dir_all(&root).unwrap();
        std::fs::create_dir_all(tools.join("bin")).unwrap();
        // The program runs by the name of its file: a shell does what a driver does here, and the others do nothing.
        for (from, to) in [("/bin/sh", "gcc"), ("/bin/true", "as"), ("/bin/true", "other")] {
            std::fs::copy(from, tools.join("bin").join(to)).unwrap();
        }
        let output = root.join("out.o");
        std::fs::write(&output, "an object").unwrap();
        for (gives, program, is_bound) in [
            ("WHERE=$PWD/x", "other", true),
            ("WHERE=$PWD/x", "as", false),
            ("unset PWD; WHERE=/nowhere/x", "other", false),
        ] {
            let started = tools.join("bin").join(program);
            let does = format!("{gives} {}", started.display());
            let command = [tools.join("bin/gcc").into_os_string(), "-c".into(), does.clone().into()];
            let environment = Some(vec![("PATH".to_owned(), "/usr/bin:/bin".into())]);
            let watch = Watch { environment, unmarked: true, ..Watch::default() };
            let mut process = recorder(watch).and_then(|mut starter| starter.start(&command, &root)).unwrap();
            assert_eq!(process.wait().unwrap(), None, "{does}");
            let mut record =
                Record::new(process, &root, &base.join("tmp"), &output, Some(tools.clone()), false, Vec::new());
            let seen = record.seen("step", &[], &[]).unwrap();
            let used = seen.own.iter().chain(seen.lists.iter().flat_map(|(_, used)| used));
            let asks = used.filter(|(question, _)| *question == Question::Place(String::new())).count();
            assert_eq!((asks > 0, record.bound.is_some()), (is_bound, is_bound), "{does}: {:?}", record.bound);
            let names_it = |why: &String| why.starts_with(&started.display().to_string());
            assert!(record.bound.iter().all(names_it), "{does}: {:?}", record.bound);
            assert!(seen.knows_root.contains(&tools.join("bin/gcc").display().to_string()), "{does}: the driver asked");
        }
        std::fs::remove_dir_all(&base).unwrap();
    }

    /// The driver asks how much memory there is and which processors, looks for a helper, and starts a program that asks how many of the
    /// processors it may use. Each program asks who runs it, for its limits and for a terminal. What of that no C tool writes is accepted where only C tools ran,
    /// and nothing of it where another program did, a script of the project among them, or where an argument is against it.
    #[test]
    fn what_a_step_of_c_tools_alone_asks_of_the_machine_is_accepted_where_they_do_not_write_it() {
        let base = std::env::temp_dir().canonicalize().unwrap().join(format!("leanplug-beside-{}", std::process::id()));
        let (root, tools) = (base.join("project"), base.join("tools"));
        std::fs::create_dir_all(&root).unwrap();
        std::fs::create_dir_all(tools.join("bin")).unwrap();
        // The program runs by the name of its file: a shell does what a driver does here.
        for (from, to) in
            [("/bin/sh", "gcc"), ("/bin/true", "nm"), ("/usr/bin/nproc", "as"), ("/usr/bin/nproc", "other")]
        {
            std::fs::copy(from, tools.join("bin").join(to)).unwrap();
        }
        let (known, other, script) = (tools.join("bin/as"), tools.join("bin/other"), root.join("as"));
        std::fs::write(&script, format!("#!/bin/sh\nexec {}\n", known.display())).unwrap();
        std::fs::set_permissions(&script, std::os::unix::fs::PermissionsExt::from_mode(0o755)).unwrap();
        let output = root.join("out.o");
        std::fs::write(&output, "an object").unwrap();
        let all = ["cpus", "identity", "limits", "memory", "processors", "terminal"];
        for (program, beside, accepted) in [
            (&known, &BESIDE[..], &["cpus", "identity", "limits", "memory", "terminal"][..]),
            (&known, &BESIDE[..4], &["identity", "limits", "memory", "terminal"][..]),
            (&known, &[], &[]),
            (&other, &BESIDE[..], &[]),
            (&script, &BESIDE[..], &[]),
        ] {
            let looks = format!("[ -x {} ]", tools.join("bin/nm").display());
            let does = format!("read a < /proc/meminfo; read b < /proc/cpuinfo; {looks}; {}", program.display());
            let command = [tools.join("bin/gcc").into_os_string(), "-c".into(), does.clone().into()];
            let environment = Some(vec![("PATH".to_owned(), "/usr/bin:/bin".into())]);
            let watch = Watch { environment, unmarked: true, ..Watch::default() };
            let mut process = recorder(watch).and_then(|mut starter| starter.start(&command, &root)).unwrap();
            assert_eq!(process.wait().unwrap(), None, "{does}");
            let (scratch, installed) = (base.join("tmp"), Some(tools.clone()));
            let mut record = Record::new(process, &root, &scratch, &output, installed, false, beside.to_vec());
            let seen = record.seen("step", &[], &[]).unwrap();
            assert_eq!(seen.missing, None, "{does}");
            let (mut counts, mut does_not) = (BTreeSet::new(), BTreeSet::new());
            for (question, answer) in seen.own.iter().chain(seen.lists.iter().flat_map(|(_, used)| used)) {
                match question {
                    Question::Host(what) if all.contains(&what.as_str()) => drop(counts.insert(what.as_str())),
                    Question::Accepted(what) => {
                        assert_eq!(*answer, Answer::Found(ACCEPTED.to_owned()));
                        does_not.insert(what.strip_prefix("host: ").unwrap());
                    }
                    _ => {}
                }
            }
            assert_eq!(does_not, accepted.iter().copied().collect(), "{does}, {beside:?}");
            let rest: BTreeSet<&str> = all.into_iter().filter(|one| !accepted.contains(one)).collect();
            assert_eq!(counts, rest, "{does}, {beside:?}");
        }
        std::fs::remove_dir_all(&base).unwrap();
    }
}
