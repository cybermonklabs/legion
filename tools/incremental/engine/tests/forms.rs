//! Each form in which a program can rest on something, through a whole engine that watches it. The recorder's tests ask its
//! record of the same list. A recorder that takes its place has to pass this one too.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;
#[path = "../../observer/tests/forms/mod.rs"]
mod forms;

use common::Scratch;
use forms::{Form, Must};
use std::collections::BTreeMap;
use std::path::PathBuf;
use std::process::Command;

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
                let word = word.replace("{odd}", env!("CARGO_BIN_EXE_forms-program")).replace("{d}", &d);
                format!("'{}'", word.replace('\'', "'\\''"))
            };
            let words: Vec<String> = form.command.iter().map(word).collect();
            format!("f{number}=shell:cd {d} && exec {}", words.join(" "))
        });
        let words = [self.starter, &[env!("CARGO_BIN_EXE_incremental-engine")]].concat();
        let mut engine = Command::new(words[0]);
        engine.args(&words[1..]).arg("run").arg("--store").arg(self.scratch.store_dir());
        engine.arg("--root").arg(self.scratch.path("")).args(["--watch", "--", env!("CARGO_BIN_EXE_marked-plugin")]);
        let done = engine.args(units).output().unwrap();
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

    fn all(&self, step: impl Fn(&Form) -> &forms::Step) {
        self.forms.iter().enumerate().for_each(|(number, form)| step(form)(&self.place(number)));
    }
}

/// Runs a table: once from nothing, once with the files as they were, once with each change, and once more with them as
/// they were. The first run is of the table too: all that is wrong is named, and not only the first.
fn holds(all: &[Form], is_root: bool, starter: &'static [&'static str]) {
    let table = Table::new(all.iter().filter(|form| form.is_root == is_root).collect(), starter);
    assert!(!table.forms.is_empty());
    let mut wrong = Vec::new();
    for (round, is_changed) in [("from nothing", false), ("put back", false), ("changed", true), ("as at first", false)]
    {
        table.all(|form| &form.ready);
        if is_changed {
            table.all(|form| &form.change);
        }
        for (form, how) in table.forms.iter().zip(table.run()) {
            let (must_run, says) = match &form.must {
                _ if round == "from nothing" => (true, ""),
                Must::RunAlways(says) => (true, says.as_str()),
                Must::Run(says) => (is_changed, says.as_str()),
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
