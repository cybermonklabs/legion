//! What an accepted gap rests on (`--answers`).
//!
//! An accept lets a unit be kept although the engine can not see across a gap, such as its talk with a server. A line of the
//! file of answers names such an accept and a program that says what is on the other side: for a server, its version, its
//! settings, the content of its template. The engine asks the program once before the first unit and once after the last. A
//! record then rests on what it said: the engine answers a text that the accept takes with `accepted <digest>`, where the
//! digest is of the program's bytes, its arguments and what it said, made with the key of the store as for a variable
//! ([`crate::hidden::Hidden::answer`]). So a record with another answer, or with the plain `accepted` of an accept without a
//! line, runs once more. Where the program gives no answer, the answer is unknown, and no record that rests on it holds. Only
//! that digest goes into the store, never what the program said nor a plain digest of it, and nothing of the variables that
//! it gets. [`ask`] gives the plain digest, which stays in the engine's memory.
//!
//! Such a record holds for another run only once its own run found the same answer after its last unit as before its first.
//! Its maker names its run under [`RUN`], and that run notes in the store which answers held
//! ([`crate::store::Store::confirm`]). A run that was killed or stopped before then notes nothing, so its records that rest
//! on an answer never hold.

use crate::message::{Answer, Question};
use crate::start::ACCEPTED;
use crate::world::digest;
use crate::{Error, Result, accept};
use serde::Deserialize;
use std::ffi::OsString;
use std::io::Read;
use std::os::unix::process::CommandExt;
use std::path::Path;
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::mpsc;
use std::time::{Duration, Instant};

/// How long a program may take to say what it says.
pub const LIMIT: Duration = Duration::from_secs(10);

/// The name in [`crate::store::Maker::by`] of the run that made a record, where the run had answers of `--answers`.
pub const RUN: &str = "answers";

/// A name for a run, which no other run has.
pub fn run_name() -> String {
    static COUNT: AtomicU64 = AtomicU64::new(0);
    let since = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap_or_default();
    let count = COUNT.fetch_add(1, Ordering::Relaxed);
    digest(format!("{} {} {count}", std::process::id(), since.as_nanos()).as_bytes())[..32].to_owned()
}

/// The digest of the answer that a note of this question and answer rests on, where it rests on one: `accepted <digest>`.
pub fn rested_on<'a>(question: &Question, answer: &'a Answer) -> Option<&'a str> {
    match (question, answer) {
        (Question::Accepted(_), Answer::Found(text)) => text.strip_prefix(ACCEPTED)?.strip_prefix(' '),
        _ => None,
    }
}

/// A line of the file: an accept of the run, the program that says what it rests on, and what the run says at its end of the
/// units that rest on it.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Line {
    /// The very text of an `--accept` of the run.
    pub accept: String,
    /// The program, by its path from the root, with its arguments.
    pub program: Vec<String>,
    /// What follows the count of the units that rest on it, such as `rest on the server at 127.0.0.1:5432`.
    pub says: String,
}

impl Line {
    /// The program's path as the file has it.
    pub fn program(&self) -> &str {
        self.program.first().map_or("", String::as_str)
    }
}

/// Reads the file of answers: a JSON list of [`Line`]s.
pub fn read(file: &Path) -> Result<Vec<Line>> {
    let at = file.display();
    let bytes = std::fs::read(file).map_err(|error| Error::new(format!("{at}: {error}")))?;
    let lines: Vec<Line> = serde_json::from_slice(&bytes).map_err(|error| Error::new(format!("{at}: {error}")))?;
    for (place, line) in lines.iter().enumerate() {
        let wrong = if line.program.is_empty() {
            "it names no program"
        } else if Path::new(line.program()).is_absolute() {
            "its program is no path from the root"
        } else if lines[..place].iter().any(|one| one.accept == line.accept) {
            "a line before it has the same accept"
        } else {
            continue;
        };
        return Err(Error::new(format!("{at}: the line for \"{}\": {wrong}", line.accept)));
    }
    Ok(lines)
}

/// Asks the program of this line, in the root and with these variables alone. Gives the digest of its bytes, its arguments and
/// what it said; or why it gave no answer: it failed, it said nothing, or it took more than [`LIMIT`].
pub fn ask(line: &Line, root: &Path, variables: &[(OsString, OsString)]) -> std::result::Result<String, String> {
    let path = root.join(line.program());
    let bytes = std::fs::read(&path).map_err(|error| format!("it can not be read: {error}"))?;
    let began = Instant::now();
    let mut child = Command::new(&path)
        .args(line.program.get(1..).unwrap_or_default())
        .current_dir(root)
        .env_clear()
        .envs(variables.iter().cloned())
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        // A group of its own, so that what it starts ends with it where it takes too long.
        .process_group(0)
        .spawn()
        .map_err(|error| format!("it did not start: {error}"))?;
    let mut out = child.stdout.take().ok_or("it has no output")?;
    let (send, said) = mpsc::channel();
    // A process that it started and that keeps its output open holds this thread until the end of the group.
    std::thread::spawn(move || {
        let mut bytes = Vec::new();
        let _ = send.send(out.read_to_end(&mut bytes).map(|_| bytes));
    });
    let took = || format!("it took more than {} s", LIMIT.as_secs());
    let Some(status) = wait(&mut child, began) else {
        end(&mut child);
        return Err(took());
    };
    let said = match said.recv_timeout(LIMIT.saturating_sub(began.elapsed())) {
        Ok(Ok(said)) => said,
        Ok(Err(error)) => return Err(format!("its output can not be read: {error}")),
        Err(_) => {
            end(&mut child);
            return Err(took());
        }
    };
    // How it ended and how long it ran, and never what it printed: a connection string with a password can stand there.
    if !status.success() {
        return Err(format!("it failed ({status}) after {:.2} s", began.elapsed().as_secs_f64()));
    }
    if said.iter().all(u8::is_ascii_whitespace) {
        return Err("it said nothing".to_owned());
    }
    // The arguments as Rust writes a list, so that no argument and no output can pass for another.
    let mut all = format!("{}\n{:?}\n", digest(&bytes), line.program).into_bytes();
    all.extend_from_slice(&said);
    Ok(digest(&all))
}

/// The end of the program, or `None` where it did not end within [`LIMIT`].
fn wait(child: &mut Child, began: Instant) -> Option<ExitStatus> {
    loop {
        match child.try_wait() {
            Ok(Some(status)) => return Some(status),
            Ok(None) if began.elapsed() < LIMIT => std::thread::sleep(Duration::from_millis(10)),
            Ok(None) | Err(_) => return None,
        }
    }
}

/// Ends the program and all that it started in its group.
fn end(child: &mut Child) {
    #[cfg(target_os = "linux")]
    if let Ok(group) = i32::try_from(child.id()) {
        // SAFETY: it only sends a signal. The group is the program's own, and the program has not been waited for, or one
        // that it started still holds its output, so nobody else has that number.
        unsafe { libc::kill(-group, libc::SIGKILL) };
    }
    let _ = child.kill();
    let _ = child.wait();
}

/// What the programs said before the first unit: for each line of an accept of the run, the digest of the answer or `None`
/// where it gave none, and whether a gap of the run used it.
#[derive(Debug, Default)]
pub struct Said {
    lines: Vec<(Line, Option<String>, AtomicBool)>,
}

impl Said {
    /// The lines, each with the digest of the answer, or `None` where its program gave none.
    pub fn new(lines: Vec<(Line, Option<String>)>) -> Self {
        Self { lines: lines.into_iter().map(|(line, digest)| (line, digest, AtomicBool::new(false))).collect() }
    }

    /// The answer to an accepted text that rests on what a program said, where a line takes it, noted as used:
    /// `accepted <digest>`, or unknown where the program gave no answer, which no record holds on.
    pub fn answer(&self, what: &str) -> Option<Answer> {
        let (_, digest, used) = self.lines.iter().find(|(line, ..)| accept::fits(&line.accept, what))?;
        used.store(true, Ordering::Relaxed);
        Some(digest.as_ref().map_or(Answer::Unknown, |digest| Answer::Found(format!("{ACCEPTED} {digest}"))))
    }

    /// Each line with the digest of what its program said, and whether a gap of the run used it.
    pub fn lines(&self) -> impl Iterator<Item = (&Line, Option<&str>, bool)> {
        self.lines.iter().map(|(line, digest, used)| (line, digest.as_deref(), used.load(Ordering::Relaxed)))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn line(program: &[&str]) -> Line {
        let program = program.iter().map(|one| (*one).to_owned()).collect();
        Line { accept: "network: 127.0.0.1:5432: *".to_owned(), program, says: "rest on the server".to_owned() }
    }

    fn path() -> Vec<(OsString, OsString)> {
        std::env::var_os("PATH").map(|path| (OsString::from("PATH"), path)).into_iter().collect()
    }

    #[test]
    fn the_answer_is_a_digest_of_the_program_its_arguments_and_what_it_said() {
        let root = Path::new("/");
        let one = ask(&line(&["bin/echo", "one"]), root, &[]).unwrap();
        assert_eq!(one.len(), 64, "{one}");
        assert_eq!(ask(&line(&["bin/echo", "one"]), root, &[]).unwrap(), one);
        assert_ne!(ask(&line(&["bin/echo", "two"]), root, &[]).unwrap(), one);
        assert_ne!(ask(&line(&["bin/echo", "one", ""]), root, &[]).unwrap(), one);
        // The same words from another program.
        assert_ne!(ask(&line(&["usr/bin/printf", "one\\n"]), root, &[]).unwrap(), one);
    }

    #[test]
    fn a_program_without_an_answer_says_why() {
        let root = Path::new("/");
        let why = |program: &[&str]| ask(&line(program), root, &[]).unwrap_err();
        // How it ended and how long it ran, and nothing that it printed.
        let failed = why(&["bin/false"]);
        assert!(failed.starts_with("it failed (exit status: 1) after ") && failed.ends_with(" s"), "{failed}");
        assert_eq!(why(&["bin/true"]), "it said nothing");
        assert!(why(&["no/such/program"]).starts_with("it can not be read"));
    }

    /// `PATH` is a variable of this process, which the program gets only where it is given.
    #[test]
    fn it_gets_the_variables_that_it_is_given_and_no_others() {
        assert!(std::env::var_os("PATH").is_some());
        let program = ["usr/bin/env"];
        let said = |said: &str| {
            let mut all = format!("{}\n{program:?}\n", digest(&std::fs::read("/usr/bin/env").unwrap())).into_bytes();
            all.extend_from_slice(said.as_bytes());
            digest(&all)
        };
        let (line, root) = (line(&program), Path::new("/"));
        let one = (OsString::from("ONE"), OsString::from("1"));
        assert_eq!(ask(&line, root, std::slice::from_ref(&one)).unwrap(), said("ONE=1\n"));
        // The control: with PATH given it says more.
        assert_ne!(ask(&line, root, &[path(), vec![one]].concat()).unwrap(), said("ONE=1\n"));
    }

    /// What the program gets in its variables is no part of the answer, only what it prints of it: a password that it uses to
    /// reach the server is in no digest.
    #[test]
    fn the_variables_that_it_gets_are_no_part_of_the_answer() {
        let (line, root) = (line(&["bin/echo", "one"]), Path::new("/"));
        let with = |value: &str| ask(&line, root, &[(OsString::from("PGPASSWORD"), OsString::from(value))]).unwrap();
        assert_eq!(with("madeuppassword1"), with("madeuppassword2"));
        assert_eq!(with("madeuppassword1"), ask(&line, root, &[]).unwrap());
        // The control: a program that prints the variable gives another answer for another value.
        let printing = super::Line { program: vec!["usr/bin/env".to_owned()], ..line.clone() };
        let printed =
            |value: &str| ask(&printing, root, &[(OsString::from("PGPASSWORD"), OsString::from(value))]).unwrap();
        assert_ne!(printed("madeuppassword1"), printed("madeuppassword2"));
    }

    #[test]
    fn a_line_takes_what_its_accept_takes_and_notes_that() {
        let said = Said::new(vec![(line(&["x"]), Some("d".to_owned()))]);
        assert!(!said.lines().any(|(_, _, used)| used));
        assert_eq!(said.answer("network: 127.0.0.1:54321: refused"), None);
        assert!(!said.lines().any(|(_, _, used)| used));
        let what = "network: 127.0.0.1:5432: what it answers is not in the record";
        assert_eq!(said.answer(what), Some(Answer::Found("accepted d".into())));
        assert!(said.lines().all(|(_, _, used)| used));
        // Without an answer, nothing holds on it.
        assert_eq!(Said::new(vec![(line(&["x"]), None)]).answer(what), Some(Answer::Unknown));
    }
}
