//! `incremental-observe`: records what a command and its children used, and asks later whether any of it changed.
//!
//! The engine uses the library and never this program. It is here so that the recorder can be tried, measured and tested
//! on its own, with no engine and no plug-in.

use observer::{Ask, Fact, Got, Seen, Settings, Way, answer};
use serde::{Deserialize, Serialize};
use std::ffi::OsString;
use std::fmt::Display;
use std::io::{self, ErrorKind, Write};
use std::os::fd::{AsFd, AsRawFd};
use std::path::PathBuf;
use std::process::ExitCode;

/// The work gets `SIGPIPE` as this program got it.
#[used]
#[unsafe(link_section = ".init_array")]
static BEFORE_MAIN: extern "C" fn() = {
    extern "C" fn begins() {
        observer::starts_with_pipes_as_now();
    }
    begins
};

const USAGE: &str = "\
usage: incremental-observe run [options] -- <command>...
       incremental-observe check <record>
       incremental-observe probe

run     records what the command and its children used, and writes it as JSON
check   asks every question of a record again
probe   says what this machine lets a recorder do

options of run:
  -o <file>          where the record goes
  --root <dir>       the directory of the project; a path below it is named from here
  --result <path>    where results are made; what is below it is no input
  --variable <name>  a variable that the work is given
  --accept <gap>     a gap that the client accepts: a kind, `kind: its very text`, or `kind: a beginning*`
  --mark <dir>       where the work says that a unit begins and ends
  --unit <name>      write the record of this unit, and not of the whole process
  --by notify|trace|none   how to watch
  --threads <n>      how many threads serve the stops
  --cache <file>     the digests of files whose stamp has not moved

Exit status of check: 0 nothing changed. 10 something did. 11 the record is incomplete. 65 the record could not be read.";

/// A record, as this program writes it.
#[derive(Serialize, Deserialize)]
struct Record {
    command: Vec<String>,
    root: String,
    unit: Option<String>,
    ended: i32,
    /// Whether nothing is missing.
    whole: bool,
    /// What was not seen, and is not accepted.
    gaps: Vec<String>,
    /// What was not seen and the client accepted. It is not compared.
    accepted: Vec<String>,
    /// What no record of this recorder holds.
    never_seen: Vec<String>,
    /// Every question with the answer that the work got.
    asked: Vec<Asked>,
    /// How many calls stopped, and how many asked something new.
    calls: u64,
    first: u64,
    watch_ms: u64,
    settle_ms: u64,
    /// The processor time of the recorder itself, without the work.
    own_cpu_ms: f64,
}

/// One question and its answer, as JSON.
#[derive(Serialize, Deserialize)]
struct Asked {
    ask: Ask,
    got: Got,
}

fn facts(seen: &Seen) -> Vec<Fact> {
    let shared = seen.shared.iter().flat_map(|(_, facts)| facts.iter().cloned());
    seen.asked.iter().cloned().chain(shared).collect()
}

struct Options {
    settings: Settings,
    out: Option<PathBuf>,
    unit: Option<String>,
    command: Vec<OsString>,
}

fn options(given: &mut impl Iterator<Item = OsString>) -> Result<Options, String> {
    let root = std::env::current_dir().unwrap_or_default();
    let mut options =
        Options { settings: Settings { root, ..Settings::default() }, out: None, unit: None, command: Vec::new() };
    while let Some(option) = given.next() {
        let mut value = || given.next().ok_or_else(|| format!("{} needs a value", option.display()));
        let text = |value: OsString| value.into_string().map_err(|_| "an option is not UTF-8".to_owned());
        match option.to_str() {
            Some("-o") => options.out = Some(value()?.into()),
            Some("--root") => options.settings.root = PathBuf::from(value()?),
            Some("--result") => options.settings.results.push(PathBuf::from(value()?)),
            Some("--variable") => options.settings.variables.push(text(value()?)?),
            Some("--accept") => options.settings.accepted.push(text(value()?)?),
            Some("--mark") => options.settings.mark = Some(PathBuf::from(value()?)),
            Some("--unit") => options.unit = Some(text(value()?)?),
            Some("--cache") => options.settings.cache = Some(PathBuf::from(value()?)),
            // Only for the controls of the tests: the recorder does not see these calls.
            Some("--blind") => {
                options.settings.blind.push(text(value()?)?.parse().map_err(|_| "--blind needs a call number")?);
            }
            Some("--threads") => {
                options.settings.threads = text(value()?)?.parse().map_err(|_| "--threads needs a number")?;
            }
            Some("--by") => {
                options.settings.way = match text(value()?)?.as_str() {
                    "notify" => Way::Notify,
                    "trace" => Way::Trace,
                    "none" => Way::None,
                    other => return Err(format!("--by does not know {other}")),
                };
            }
            Some("--") => {
                options.command = given.collect();
                break;
            }
            _ => return Err(format!("{} is no option", option.display())),
        }
    }
    if options.command.is_empty() {
        return Err("there is no command: put it after --".to_owned());
    }
    options.settings.root = options
        .settings
        .root
        .canonicalize()
        .map_err(|error| format!("{}: {error}", options.settings.root.display()))?;
    Ok(options)
}

fn run(options: &Options) -> Result<i32, String> {
    let env: Vec<(String, OsString)> = std::env::vars_os()
        .filter_map(|(name, value)| Some((name.into_string().ok()?, value)))
        .filter(|(name, _)| options.settings.variables.contains(name))
        .chain(options.settings.mark.iter().map(|at| (observer::MARK.to_owned(), at.clone().into_os_string())))
        .collect();
    let start = std::time::Instant::now();
    let mut watched = observer::start(&options.command, &options.settings.root, &env, &options.settings, false)
        .map_err(|error| format!("the work could not be watched, and did not start: {error}"))?;
    let ended = watched.wait().map_err(|error| error.to_string())?;
    let watch_ms = start.elapsed().as_millis() as u64;
    let seen = match &options.unit {
        Some(unit) => watched.seen(unit, &options.settings.results, &[]),
        None => watched.whole(&[]),
    };
    watched.save().map_err(|error| format!("the digests were not saved: {error}"))?;
    let (calls, first) = watched.counts();
    let record = Record {
        command: options.command.iter().map(|word| word.to_string_lossy().into_owned()).collect(),
        root: options.settings.root.display().to_string(),
        unit: options.unit.clone(),
        ended,
        whole: seen.gaps.is_empty(),
        gaps: seen.gaps.clone(),
        accepted: seen.accepted.iter().cloned().collect(),
        never_seen: observer::NEVER_SEEN.iter().map(|what| (*what).to_owned()).collect(),
        asked: facts(&seen).into_iter().map(|(ask, got)| Asked { ask, got }).collect(),
        calls,
        first,
        watch_ms,
        settle_ms: start.elapsed().as_millis() as u64 - watch_ms,
        own_cpu_ms: own_cpu_ms(),
    };
    if let Some(out) = &options.out {
        let text = serde_json::to_vec(&record).map_err(|error| error.to_string())?;
        std::fs::write(out, text).map_err(|error| format!("{}: {error}", out.display()))?;
    }
    for (one, what) in observer::accept::tally().unfit() {
        let what =
            format!("--accept {one:?} took nothing, and {what:?} begins with it: a beginning needs a * at the end");
        let _ = line(io::stderr().lock(), what);
    }
    Ok(ended)
}

/// Writes a line. Whether a full pipe lets its writer wait or refuses more is a setting of the pipe, and the work has the same one and can
/// change it. `println!` ends this program where the pipe refuses more, and then nobody gets the exit code of the work.
fn line(mut to: impl Write + AsFd, text: impl Display) -> io::Result<()> {
    let text = format!("{text}\n");
    let mut left = text.as_bytes();
    while !left.is_empty() {
        match to.write(left) {
            Ok(0) => return Err(ErrorKind::WriteZero.into()),
            Ok(done) => left = &left[done..],
            Err(error) if error.kind() == ErrorKind::WouldBlock => {
                let mut poll = libc::pollfd { fd: to.as_fd().as_raw_fd(), events: libc::POLLOUT, revents: 0 };
                // SAFETY: it is one struct, and the output is open. Where a signal ends the wait, the next write waits again.
                unsafe { libc::poll(&raw mut poll, 1, -1) };
            }
            Err(error) if error.kind() == ErrorKind::Interrupted => {}
            Err(error) => return Err(error),
        }
    }
    to.flush()
}

/// Writes a line of what was asked for.
fn print(text: impl Display) -> Result<(), String> {
    line(io::stdout().lock(), text).map_err(|error| format!("the standard output: {error}"))
}

/// The processor time that this process used so far, without its children.
fn own_cpu_ms() -> f64 {
    let mut used: libc::rusage = unsafe { std::mem::zeroed() };
    unsafe { libc::getrusage(libc::RUSAGE_SELF, &raw mut used) };
    let ms = |time: libc::timeval| time.tv_sec as f64 * 1000.0 + time.tv_usec as f64 / 1000.0;
    ms(used.ru_utime) + ms(used.ru_stime)
}

/// Asks every question of a record again.
fn check(file: &str) -> Result<i32, String> {
    let text = std::fs::read(file).map_err(|error| format!("{file}: {error}"))?;
    let record: Record = serde_json::from_slice(&text).map_err(|error| format!("{file}: {error}"))?;
    let root = PathBuf::from(&record.root);
    let mut changed = Vec::new();
    for Asked { ask, got } in &record.asked {
        let at = |path: &String| {
            if path.starts_with('/') { PathBuf::from(path) } else { root.join(path) }
        };
        let now = match ask {
            Ask::File(path) => answer::now(&Ask::File(at(path).display().to_string())),
            Ask::Link(path) => answer::now(&Ask::Link(at(path).display().to_string())),
            Ask::Dir(path, without) => answer::now(&Ask::Dir(at(path).display().to_string(), without.clone())),
            Ask::Others(path, own) => answer::now(&Ask::Others(at(path).display().to_string(), own.clone())),
            Ask::May(path, what) => answer::now(&Ask::May(at(path).display().to_string(), what.clone())),
            other => answer::now(other),
        };
        if now != *got {
            changed.push(format!("{}: was {}, is {}", short_ask(ask), short(got), short(&now)));
        }
    }
    for one in &changed {
        print(format_args!("changed: {one}"))?;
    }
    for gap in &record.gaps {
        print(format_args!("gap: {gap}"))?;
    }
    for gap in &record.accepted {
        print(format_args!("accepted: {gap}"))?;
    }
    Ok(match (changed.is_empty(), record.whole) {
        (false, _) => 10,
        (true, false) => 11,
        (true, true) => 0,
    })
}

fn short_ask(ask: &Ask) -> String {
    match ask {
        Ask::File(path) => format!("file {path}"),
        Ask::Link(path) => format!("link {path}"),
        Ask::Dir(path, _) => format!("the names in {path}"),
        Ask::Others(path, _) => format!("what others have in {path}"),
        Ask::May(path, what) => format!("whether it may {what} {path}"),
        Ask::Variable(name) => format!("variable {name}"),
        Ask::Host(what) => format!("the machine's {what}"),
        Ask::Place(name) if name.is_empty() => "where the root is: a call named a path below it whole".to_owned(),
        Ask::Place(name) => format!("where the place {name} is: a call named a path below it whole"),
        Ask::Told(name, _) => format!("where the root is: a program was started with it in the variable {name}"),
    }
}

fn short(got: &Got) -> String {
    match got {
        Got::Found(text) if text.len() > 16 => format!("{}…", &text[..12]),
        Got::Found(text) => text.clone(),
        Got::Absent => "nothing".to_owned(),
        Got::Unknown => "not known".to_owned(),
    }
}

/// What this machine lets a recorder do.
fn probe() -> Result<i32, String> {
    let host = |name| match answer::host(name) {
        Got::Found(text) => text,
        _ => "not known".to_owned(),
    };
    print(format_args!("kernel: {}", host("uname")))?;
    print(format_args!("seccomp user notification: {}", if observer::can_notify() { "yes" } else { "no" }))?;
    print(format_args!("identity: {}", host("identity")))?;
    Ok(0)
}

fn main() -> ExitCode {
    let mut given = std::env::args_os().skip(1);
    let command = given.next();
    let done = match command.as_deref().and_then(|word| word.to_str()) {
        Some("run") => options(&mut given).and_then(|options| run(&options)),
        Some("check") => match given.next().as_ref().and_then(|file| file.to_str()) {
            Some(file) => check(file),
            None => Err("check takes a record".to_owned()),
        },
        Some("probe") => probe(),
        _ => Err(USAGE.to_owned()),
    };
    match done {
        Ok(code) => ExitCode::from(u8::try_from(code).unwrap_or(1)),
        Err(error) => {
            let _ = line(io::stderr().lock(), format_args!("incremental-observe: {error}"));
            ExitCode::from(64)
        }
    }
}
