//! Each form in which a program can rest on something, through a whole engine that watches it. The recorder's tests ask its
//! record of the same list. A recorder that takes its place has to pass this one too.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;
#[path = "../../observer/tests/forms/mod.rs"]
mod forms;

use common::{Scratch, program_at};
use forms::{Form, Must};
use std::collections::BTreeMap;
use std::path::PathBuf;
use std::process::Command;
use std::sync::atomic::{AtomicBool, Ordering::SeqCst};
use std::time::Duration;

/// The forms of one table in one project: a unit and a directory for each, and one process that works on them all.
struct Table<'a> {
    scratch: Scratch,
    forms: Vec<&'a Form>,
    /// Starts the engine, with its words.
    starter: &'static [&'static str],
}

impl Drop for Table<'_> {
    fn drop(&mut self) {
        // Some directories may not be read, so that the scratch directory could not be taken away.
        (0..self.forms.len()).for_each(|number| forms::take_all(&self.place(number)));
    }
}

impl<'a> Table<'a> {
    fn new(forms: Vec<&'a Form>, starter: &'static [&'static str]) -> Self {
        let table = Self { scratch: Scratch::new(), forms, starter };
        (0..table.forms.len()).for_each(|number| std::fs::create_dir(table.place(number)).unwrap());
        table
    }

    fn place(&self, number: usize) -> PathBuf {
        self.scratch.path(&format!("f{number}"))
    }

    /// What the engine says of each form in this run: `ran: why`, `kept: why`.
    fn run(&self) -> Vec<String> {
        let units = self.forms.iter().enumerate().map(|(number, form)| {
            let d = self.place(number).display().to_string();
            let word = |word: &String| {
                let word = word.replace("{odd}", program_at(env!("CARGO_BIN_EXE_forms-program"))).replace("{d}", &d);
                format!("'{}'", word.replace('\'', "'\\''"))
            };
            let words: Vec<String> = form.command.iter().map(word).collect();
            format!("f{number}=shell:cd {d} && exec {}", words.join(" "))
        });
        let words = [self.starter, &[program_at(env!("CARGO_BIN_EXE_incremental-engine"))]].concat();
        let mut engine = Command::new(words[0]);
        engine.args(&words[1..]).arg("run").arg("--store").arg(self.scratch.store_dir());
        engine.arg("--root").arg(self.scratch.path("")).args([
            "--watch",
            "--",
            program_at(env!("CARGO_BIN_EXE_marked-plugin")),
        ]);
        let is_over = AtomicBool::new(false);
        let done = std::thread::scope(|scope| {
            scope.spawn(|| self.does_meanwhile(&is_over));
            let done = engine.args(units).output();
            is_over.store(true, SeqCst);
            done.unwrap()
        });
        assert!(done.status.success(), "{}", String::from_utf8_lossy(&done.stderr));
        let said = String::from_utf8(done.stdout).unwrap();
        let line = |line: &str| {
            let (word, rest) = line.split_once(' ')?;
            let (unit, why) = rest.trim_start().split_once(": ")?;
            Some((unit.to_owned(), format!("{word}: {why}")))
        };
        let mut said: BTreeMap<String, String> = said.lines().filter_map(line).collect();
        let of = |number: usize| said.remove(&format!("f{number}")).expect("each unit has an end");
        (0..self.forms.len()).map(of).collect()
    }

    /// Does what somebody else does while the units run, each once its unit is that far, until the engine has ended.
    fn does_meanwhile(&self, is_over: &AtomicBool) {
        let steps = |(number, form): (usize, &&'a Form)| Some((self.place(number), form.meanwhile.as_ref()?));
        let mut left: Vec<_> = self.forms.iter().enumerate().filter_map(steps).collect();
        while !left.is_empty() && !is_over.load(SeqCst) {
            left.retain(|(place, step)| !forms::does_meanwhile(step, place));
            std::thread::sleep(Duration::from_millis(1));
        }
    }

    fn all(&self, step: impl Fn(&Form) -> &forms::Step) {
        self.each(|form| Some(step(form)));
    }

    fn each(&self, step: impl Fn(&Form) -> Option<&forms::Step>) {
        let steps = self.forms.iter().enumerate().filter_map(|(number, form)| Some((number, step(form)?)));
        steps.for_each(|(number, step)| step(&self.place(number)));
    }
}

/// Runs a table: once from nothing, once with the files as they were, once with each change, and once more with them as
/// they were. The first run is of the table too: all that is wrong is named, and not only the first. A form that may not read a file finds the
/// one of the run before in the second run, and is kept. In the last run it finds one that was made anew, and runs.
fn holds(all: &[Form], is_root: bool, starter: &'static [&'static str]) {
    let table = Table::new(all.iter().filter(|form| form.is_root == is_root).collect(), starter);
    assert!(!table.forms.is_empty());
    let mut wrong = Vec::new();
    for (round, is_changed) in [("from nothing", false), ("put back", false), ("changed", true), ("as at first", false)]
    {
        let is_left = |form: &Form| form.is_unread && round == "put back";
        table.each(|form| (!is_left(form)).then_some(&form.ready));
        if is_changed {
            table.all(|form| &form.change);
        }
        for (form, how) in table.forms.iter().zip(table.run()) {
            let (must_run, says) = match &form.must {
                _ if round == "from nothing" => (true, ""),
                Must::RunAlways(says) => (true, says.as_str()),
                Must::Run(says) => (is_changed || form.is_unread && round == "as at first", says.as_str()),
                Must::Keep => (false, ""),
            };
            if how.starts_with("ran") != must_run {
                let word = if must_run { "a wrong keep" } else { "it ran for nothing" };
                wrong.push(format!("{round}: {word}: {} {:?} ({says}): {how}", form.name, form.command));
            }
        }
    }
    println!("{} forms, 4 runs", table.forms.len());
    assert!(wrong.is_empty(), "{} of {} forms:\n{}", wrong.len(), table.forms.len(), wrong.join("\n"));
}

#[test]
fn a_right_that_a_unit_used_counts_in_every_form() {
    forms::rights_bind();
    holds(&forms::rights::forms(), false, &[]);
}

/// The files stay in their places, so that the engine knows them all by their stamps when only a right changes.
#[test]
fn a_right_counts_where_nothing_else_of_the_file_changed() {
    forms::rights_bind();
    let all = forms::rights::forms();
    let table = Table::new(all.iter().filter(|form| form.in_place.is_some()).collect(), &[]);
    table.all(|form| &form.ready);
    let later = || std::thread::sleep(Duration::from_millis(100));
    // A form that the second run keeps leaves its files as they were, so its last run does the same as its first one. One that
    // makes a name or takes it away finds it done, and needs no right for that any more. The third run knows all by stamps.
    let runs = [(); 3].map(|()| {
        later();
        table.run()
    });
    later();
    table.all(|form| form.in_place.as_ref().expect("only those are in the table"));
    let changed = table.run();
    let is_kept = |how: &String| how.starts_with("kept");
    let judged: Vec<usize> =
        (0..table.forms.len()).filter(|number| runs[1..].iter().all(|run| is_kept(&run[*number]))).collect();
    let wrong = judged.iter().filter(|number| is_kept(&changed[**number]));
    let wrong: Vec<_> =
        wrong.map(|number| format!("{} {:?}", table.forms[*number].name, table.forms[*number].command)).collect();
    println!("{} forms, {} of them kept by the second run and the third", table.forms.len(), judged.len());
    assert!(judged.len() * 3 > table.forms.len() * 2, "UNKNOWN: only {} of {}", judged.len(), table.forms.len());
    assert!(wrong.is_empty(), "wrong keeps:\n{}", wrong.join("\n"));
}

/// No time of a file says that its file system may only be read from now on.
#[test]
fn a_mount_that_may_only_be_read_counts() {
    let scratch = Scratch::new();
    std::fs::create_dir(scratch.path("on")).unwrap();
    scratch.write("on/a", "1");
    let unit = format!("u=shell:exec '{}' opens 1 on/a", program_at(env!("CARGO_BIN_EXE_forms-program")));
    let line = r#"run() { sleep 0.1; "$1" run --store "$2" --root . --watch -- "$3" "$4" | sed -n '/ u: /p'; }
        mount --bind on on || { echo "no mount"; exit; }
        run "$@"; run "$@"; run "$@"
        mount -o remount,bind,ro on || { echo "no mount"; exit; }
        run "$@"
        mount -o remount,bind,rw on; run "$@""#;
    let mut shell = Command::new("/usr/bin/unshare");
    shell.args(["--user", "--map-root-user", "--mount", "/bin/sh", "-c", line, "sh"]);
    shell.arg(program_at(env!("CARGO_BIN_EXE_incremental-engine"))).arg(scratch.store_dir());
    shell.args([program_at(env!("CARGO_BIN_EXE_marked-plugin")), &unit]).current_dir(scratch.path(""));
    let Ok(done) = shell.output() else { return println!("not tried: there is no unshare") };
    let said = String::from_utf8(done.stdout).unwrap();
    if !done.status.success() || said.contains("no mount") {
        return println!("not tried: the kernel gives this user no mount: {}", String::from_utf8_lossy(&done.stderr));
    }
    let said: Vec<&str> = said.lines().collect();
    let words: Vec<&str> = said.iter().filter_map(|line| line.split_whitespace().next()).collect();
    assert_eq!(words, ["ran", "kept", "kept", "ran", "kept"], "{said:?}");
    assert!(said[3].contains(r#"["on/a","write"]} was yes"#), "{said:?}");
    println!("tried with a mount");
}

/// The time of a file is the same for each user, and its right to read is not.
#[test]
fn what_one_user_could_read_of_a_file_is_no_answer_for_another_user() {
    let scratch = Scratch::new();
    scratch.write("secret", "1");
    let closed = std::os::unix::fs::PermissionsExt::from_mode(0o000);
    std::fs::set_permissions(scratch.path("secret"), closed).unwrap();
    if std::fs::read(scratch.path("secret")).is_ok() {
        return println!("NOT CHECKED: this user may read each file");
    }
    let line = r#"run() { sleep 0.1; "$@" run --store "$store" --root . --watch -- "$plugin" "$unit" | sed -n '/ u: /p'; }
        root="unshare --user --map-root-user"
        $root cat secret > /dev/null || { echo "no root"; exit; }
        run $root "$1"; run $root "$1"; run "$1"; run "$1"; run $root "$1""#;
    let mut shell = Command::new("/bin/sh");
    shell
        .args(["-c", line, "sh", program_at(env!("CARGO_BIN_EXE_incremental-engine"))])
        .env("store", scratch.store_dir());
    shell
        .env("plugin", program_at(env!("CARGO_BIN_EXE_marked-plugin")))
        .env("unit", "u=shell:cat secret 2> /dev/null; true");
    let done = shell.current_dir(scratch.path("")).output().unwrap();
    let said = String::from_utf8(done.stdout).unwrap();
    if said.contains("no root") {
        return println!(
            "NOT CHECKED: the kernel gives this user no namespace: {}",
            String::from_utf8_lossy(&done.stderr)
        );
    }
    let words: Vec<&str> = said.lines().filter_map(|line| line.split_whitespace().next()).collect();
    // The last one is kept by the record of the first: that one is still there, and its user reads the same again.
    assert_eq!(words, ["ran", "kept", "ran", "kept", "kept"], "{said}{}", String::from_utf8_lossy(&done.stderr));
    println!("tried with two users");
}

#[test]
fn what_changes_after_a_unit_used_it_and_before_its_end_counts_in_every_form() {
    forms::rights_bind();
    holds(&forms::meanwhile::forms(), false, &[]);
}

#[test]
fn what_a_refused_start_rests_on_counts_in_every_form() {
    forms::rights_bind();
    holds(&forms::starts::forms(), false, &[]);
}

#[test]
fn a_path_by_way_of_what_a_process_has_open_counts_in_every_form() {
    holds(&forms::open::forms(), false, &[]);
}

#[test]
fn a_right_that_root_has_counts_in_every_form() {
    match forms::root() {
        Some(starter) => holds(&forms::rights::forms(), true, starter),
        None => println!("not tried: the kernel gives this user no namespace"),
    }
}
