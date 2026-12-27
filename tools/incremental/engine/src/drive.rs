//! The engine drives: it asks for the units, decides about each after what it needs, and runs those that it must.

use crate::engine::Engine;
use crate::message::{Ended, Unit, Verdict, Why};
use crate::{Error, Result};
use std::collections::{BTreeMap, BTreeSet};

/// How a unit ended.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum End {
    /// An earlier result was given out, and its outputs were in their place.
    Kept,
    /// An earlier result was given out, and an output was put back.
    Restored,
    /// It ran and has a result.
    Ran(Why),
    /// It ran and has no result.
    Failed(Why, String),
    /// It could not run.
    CannotRun(String),
}

impl End {
    /// Whether the unit has a result.
    pub fn is_good(&self) -> bool {
        matches!(self, Self::Kept | Self::Restored | Self::Ran(_))
    }
}

/// Settles these units and all that they need, or all units where `wanted` is empty. Up to `jobs` run at the same time.
pub fn drive(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    let mut before = BTreeMap::new();
    loop {
        let number = engine.store().withdrawn()?.number;
        let mut ends = once(engine, wanted, jobs)?;
        for (unit, end) in ends.iter_mut().filter(|(_, end)| **end == End::Kept) {
            if let Some(ran) = before.remove(unit) {
                *end = ran;
            }
        }
        if engine.store().withdrawn()?.number == number {
            return Ok(ends);
        }
        before = ends.into_iter().filter(|(_, end)| matches!(end, End::Ran(_))).collect();
    }
}

/// The units as they are known now, with those that each unit made.
struct Plan {
    units: BTreeMap<String, Unit>,
    made: BTreeMap<String, Vec<String>>,
}

impl Plan {
    fn new(engine: &mut Engine, ends: &BTreeMap<String, End>) -> Result<Self> {
        let mut plan = Self { units: BTreeMap::new(), made: BTreeMap::new() };
        let mut next = plan.add(engine.units(None)?)?;
        while let Some(unit) = next.pop() {
            if plan.units[&unit].makes && ends.get(&unit).is_some_and(End::is_good) {
                let made = plan.add(engine.units(Some(&unit))?)?;
                next.extend(made.iter().cloned());
                plan.made.insert(unit, made);
            }
        }
        Ok(plan)
    }

    fn add(&mut self, units: Vec<Unit>) -> Result<Vec<String>> {
        let names = units.iter().map(|unit| unit.unit.clone()).collect();
        for unit in units {
            if let Some(twice) = self.units.insert(unit.unit.clone(), unit) {
                return Err(Error::new(format!("the unit {} is listed twice", twice.unit)));
            }
        }
        Ok(names)
    }

    /// These units with all that they need and all that is made by them.
    fn needed(&self, wanted: &[String]) -> Result<BTreeSet<String>> {
        let mut all = BTreeSet::new();
        let mut next = wanted.to_vec();
        while let Some(unit) = next.pop() {
            let listed = self.units.get(&unit).ok_or_else(|| Error::new(format!("there is no unit {unit}")))?;
            if all.insert(unit.clone()) {
                next.extend(listed.needs.iter().cloned());
                next.extend(self.made.get(&unit).into_iter().flatten().cloned());
            }
        }
        Ok(all)
    }

    fn is_settled(&self, unit: &str, ends: &BTreeMap<String, End>) -> bool {
        ends.contains_key(unit) && self.made.get(unit).into_iter().flatten().all(|made| self.is_settled(made, ends))
    }

    /// The first without a result, of this unit and those that it made.
    fn bad<'a>(&'a self, unit: &'a str, ends: &BTreeMap<String, End>) -> Option<&'a str> {
        if ends.get(unit).is_some_and(|end| !end.is_good()) {
            return Some(unit);
        }
        self.made.get(unit).into_iter().flatten().find_map(|made| self.bad(made, ends))
    }
}

fn once(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    let mut ends: BTreeMap<String, End> = BTreeMap::new();
    loop {
        let plan = Plan::new(engine, &ends)?;
        let wanted = if wanted.is_empty() { plan.units.keys().cloned().collect() } else { wanted.to_vec() };
        let needed = plan.needed(&wanted)?;
        let open: Vec<&Unit> =
            needed.iter().filter(|unit| !ends.contains_key(*unit)).map(|unit| &plan.units[unit]).collect();
        if open.is_empty() {
            return Ok(ends);
        }
        let ready = open.iter().filter(|unit| unit.needs.iter().all(|need| plan.is_settled(need, &ends)));
        let ready: Vec<&Unit> = ready.copied().collect();
        if ready.is_empty() {
            let units: Vec<&str> = open.iter().map(|unit| unit.unit.as_str()).collect();
            return Err(Error::new(format!("these units need each other: {}", units.join(", "))));
        }
        let mut level = Vec::new();
        for unit in ready {
            match unit.needs.iter().find_map(|need| plan.bad(need, &ends)) {
                Some(bad) => {
                    let why = format!("it needs {bad}, which has no result");
                    ends.insert(unit.unit.clone(), End::CannotRun(why));
                }
                None => level.push(unit.clone()),
            }
        }
        settle(engine, &level, jobs, &mut ends)?;
    }
}

fn settle(engine: &mut Engine, units: &[Unit], jobs: usize, ends: &mut BTreeMap<String, End>) -> Result<()> {
    let mut run = BTreeMap::new();
    for (unit, verdict) in units.iter().zip(engine.hold(units)?) {
        let end = match verdict {
            Verdict::Run(why) => Err(why),
            Verdict::CannotRun(why) => Ok(End::CannotRun(why)),
            Verdict::Keep { .. } | Verdict::Restore { .. } => match engine.give(&unit.unit)? {
                Verdict::Run(why) => Err(why),
                _ if matches!(verdict, Verdict::Restore { .. }) => Ok(End::Restored),
                _ => Ok(End::Kept),
            },
        };
        match end {
            Ok(end) => drop(ends.insert(unit.unit.clone(), end)),
            Err(why) => drop(run.insert(unit.unit.clone(), why)),
        }
    }
    if run.is_empty() {
        return Ok(());
    }
    let names: Vec<String> = run.keys().cloned().collect();
    let rans = engine.run(&names, jobs)?;
    for ran in rans.ran.iter().filter(|ran| ran.ended != Ended::NotRun) {
        if let Some(why) = run.remove(&ran.unit) {
            let end = match ran.ended {
                Ended::Done => End::Ran(why),
                _ => End::Failed(why, ran.word.clone().unwrap_or_default()),
            };
            ends.insert(ran.unit.clone(), end);
        }
    }
    if run.len() == names.len() {
        let none = || End::CannotRun("the plug-in ran nothing that it was asked to".to_owned());
        ends.extend(run.into_keys().map(|unit| (unit, none())));
    }
    Ok(())
}
