//! The order: which units are ready, because everything that they need is settled.

use crate::message::Unit;
use crate::{Error, Result};
use std::collections::{BTreeMap, BTreeSet, HashMap};

/// The number of a unit in a [`Plan`].
type No = usize;

/// The units that are wanted, with all that they need and all that those make.
#[derive(Default)]
pub struct Plan {
    all: Vec<Planned>,
    by_name: HashMap<String, No>,
    ready: Vec<No>,
    held_back: Vec<No>,
    /// Whether a unit was taken before one from which it turned out to read had its end.
    took_early: bool,
}

struct Planned {
    unit: Unit,
    /// The units from which it only turned out to read.
    reads: Vec<No>,
    is_needed: bool,
    is_decided: bool,
    /// Whether it has its end, and all that it made is added.
    has_end: bool,
    /// How many units it still waits for, which it needs.
    waits: usize,
    /// How many it still waits for from which it only turned out to read.
    waits_to_read: usize,
    /// The units that wait for it, and whether they need it.
    behind: Vec<(No, bool)>,
    /// Itself, until it has an end, and the units that it made and that are not settled.
    open: usize,
    maker: Option<No>,
    /// The first without a result, of this unit and those that it made.
    bad: Option<No>,
}

impl Plan {
    /// Adds the units that this one made, or those of the project. `reads` has the units from which each one turned out to
    /// read.
    pub fn add(
        &mut self,
        maker: Option<&str>,
        units: &[Unit],
        reads: &BTreeMap<String, BTreeSet<String>>,
        wanted: impl Fn(&str) -> bool,
    ) -> Result<()> {
        let maker = maker.map(|maker| self.number(maker)).transpose()?;
        let first = self.all.len();
        for unit in units {
            if self.by_name.insert(unit.unit.clone(), self.all.len()).is_some() {
                return Err(Error::new(format!("the unit {} is listed twice", unit.unit)));
            }
            self.all.push(Planned {
                unit: unit.clone(),
                reads: Vec::new(),
                is_needed: false,
                is_decided: false,
                has_end: false,
                waits: 0,
                waits_to_read: 0,
                behind: Vec::new(),
                open: 1,
                maker,
                bad: None,
            });
        }
        let mut next = Vec::new();
        for no in first..self.all.len() {
            if let Some(maker) = maker {
                self.all[maker].open += 1;
            }
            if wanted(&self.all[no].unit.unit) || maker.is_some_and(|maker| self.all[maker].is_needed) {
                next.push(no);
            }
        }
        let mut added = Vec::new();
        while let Some(no) = next.pop() {
            if !std::mem::replace(&mut self.all[no].is_needed, true) {
                added.push(no);
                for need in self.all[no].unit.needs.clone() {
                    next.push(self.number(&need)?);
                }
            }
        }
        added.sort_unstable();
        for no in added {
            let needs =
                self.all[no].unit.needs.iter().map(|need| self.number(need)).collect::<Result<BTreeSet<No>>>()?;
            let reads = reads.get(&self.all[no].unit.unit).into_iter().flatten();
            let reads: BTreeSet<No> = reads.filter_map(|unit| self.by_name.get(unit).copied()).collect();
            for (other, is_need) in
                needs.iter().map(|need| (*need, true)).chain(reads.difference(&needs).map(|other| (*other, false)))
            {
                if self.is_settled(other) || !self.all[other].is_needed || self.made(no, other) {
                    continue;
                }
                self.all[other].behind.push((no, is_need));
                *self.count(no, is_need) += 1;
                if !is_need {
                    self.all[no].reads.push(other);
                }
            }
            self.look(no);
        }
        Ok(())
    }

    fn number(&self, unit: &str) -> Result<No> {
        self.by_name.get(unit).copied().ok_or_else(|| Error::new(format!("there is no unit {unit}")))
    }

    /// Whether `no` was made by `maker`, or by what that made. It then has its end already.
    fn made(&self, no: No, maker: No) -> bool {
        std::iter::successors(self.all[no].maker, |no| self.all[*no].maker).any(|one| one == maker)
    }

    /// Whether nothing waits for this one any more: it has its end, and so has each that it made, where that counts.
    fn is_settled(&self, no: No) -> bool {
        let one = &self.all[no];
        one.open == 0 || (one.has_end && one.unit.needed_alone)
    }

    fn count(&mut self, no: No, is_need: bool) -> &mut usize {
        let one = &mut self.all[no];
        if is_need { &mut one.waits } else { &mut one.waits_to_read }
    }

    fn look(&mut self, no: No) {
        let one = &self.all[no];
        if one.waits + one.waits_to_read == 0 && !one.is_decided {
            self.ready.push(no);
        }
    }

    /// Takes the units that are ready. Where there is none and nothing runs, these are the units that wait only for what
    /// they turned out to read: two of them can wait for each other. It takes `most` at a time, and the others stay ready.
    pub fn take(&mut self, is_idle: bool, most: usize) -> Vec<Unit> {
        if self.ready.is_empty() && self.held_back.is_empty() && is_idle {
            let waits = |one: &Planned| one.is_needed && !one.is_decided && one.waits == 0;
            self.ready = (0..self.all.len()).filter(|no| waits(&self.all[*no])).collect();
            self.took_early |= !self.ready.is_empty();
        }
        // One can be ready twice: as one that waits only to read, and again once it waits for nothing. A portion of such
        // ones alone would look like the end, while others are ready.
        self.ready.retain(|no| !self.all[*no].is_decided);
        let later = self.ready.split_off(most.min(self.ready.len()));
        let ready = std::mem::replace(&mut self.ready, later);
        let ready = ready.into_iter().filter(|no| !std::mem::replace(&mut self.all[*no].is_decided, true));
        let ready: Vec<No> = ready.collect();
        ready.into_iter().map(|no| self.all[no].unit.clone()).collect()
    }

    /// Whether each unit that was taken had all before it that the list says, and the list was whole from the start: no unit
    /// adds others to it.
    pub fn is_in_order(&self) -> bool {
        !self.took_early && !self.all.iter().any(|one| one.unit.makes)
    }

    /// This unit was taken, and is ready again once [`Plan::release`] is called.
    pub fn hold_back(&mut self, unit: &str) -> Result<()> {
        let no = self.number(unit)?;
        self.held_back.push(no);
        Ok(())
    }

    /// Makes the units ready that were held back. False where there is none.
    pub fn release(&mut self) -> bool {
        for no in &self.held_back {
            self.all[*no].is_decided = false;
        }
        self.ready.append(&mut self.held_back);
        !self.ready.is_empty()
    }

    /// This unit has its end, and all that it made is added.
    pub fn settle(&mut self, unit: &str, is_good: bool) -> Result<()> {
        let mut no = self.number(unit)?;
        if !is_good {
            self.all[no].bad = Some(no);
        }
        self.all[no].has_end = true;
        loop {
            self.all[no].open -= 1;
            if self.is_settled(no) {
                for (behind, is_need) in std::mem::take(&mut self.all[no].behind) {
                    *self.count(behind, is_need) -= 1;
                    self.look(behind);
                }
            }
            if self.all[no].open > 0 {
                return Ok(());
            }
            let Some(maker) = self.all[no].maker else { return Ok(()) };
            self.all[maker].bad = self.all[maker].bad.or(self.all[no].bad);
            no = maker;
        }
    }

    /// The first unit without a result, of those that this one needs and those that they made, where those count.
    pub fn bad(&self, unit: &Unit) -> Option<&str> {
        let needs = unit.needs.iter().filter_map(|need| self.by_name.get(need).copied());
        let bad = |need: No| self.all[need].bad.filter(|bad| *bad == need || !self.all[need].unit.needed_alone);
        needs.filter_map(bad).map(|bad| self.all[bad].unit.unit.as_str()).next()
    }

    /// The units from which this one only turned out to read.
    pub fn reads(&self, unit: &str) -> impl Iterator<Item = &str> {
        let reads = self.by_name.get(unit).into_iter().flat_map(|no| &self.all[*no].reads);
        reads.map(|other| self.all[*other].unit.unit.as_str())
    }

    /// The unit that made this one, the one that made that, and so on.
    pub fn makers(&self, name: &str) -> impl Iterator<Item = &str> {
        let maker = self.by_name.get(name).and_then(|no| self.all[*no].maker);
        std::iter::successors(maker, |no| self.all[*no].maker).map(|no| self.all[no].unit.unit.as_str())
    }

    /// The unit of this name, where it was added.
    pub fn unit(&self, name: &str) -> Option<&Unit> {
        self.by_name.get(name).map(|no| &self.all[*no].unit)
    }

    /// All units that were added.
    pub fn all(&self) -> impl Iterator<Item = &str> {
        self.all.iter().map(|one| one.unit.unit.as_str())
    }

    /// The needed units.
    pub fn needed(&self) -> impl Iterator<Item = &str> {
        self.all.iter().filter(|one| one.is_needed).map(|one| one.unit.unit.as_str())
    }

    /// The needed units that were not taken, each with one for which it waits.
    pub fn waiting(&self) -> impl Iterator<Item = (&str, &str)> {
        let left = self.all.iter().enumerate().filter(|(_, one)| one.is_needed && !one.is_decided);
        left.map(|(no, one)| {
            let needs = one.unit.needs.iter().filter_map(|need| self.by_name.get(need)).chain(&one.reads);
            let open = needs.copied().find(|other| !self.is_settled(*other) && !self.made(no, *other));
            (one.unit.unit.as_str(), open.map_or("", |open| self.all[open].unit.unit.as_str()))
        })
    }

    /// A needed unit that can never be ready, with one that it needs: these two stand in a circle of needs, or behind one.
    /// Nothing may be given out to run before this is known, because the build cannot end whatever it makes.
    ///
    /// Only what a unit needs counts. Two units may turn out to read from each other, and [`Plan::take`] settles that.
    /// This is for the plan as it was listed, before anything is decided: the counts of what each unit waits for are the
    /// ones from the list then, and a decision lowers them. The assertion says so, in a release build too.
    pub fn circle(&self) -> Option<(&str, &str)> {
        assert!(
            !self.all.iter().any(|one| one.is_decided),
            "the circle of needs is looked for after a unit was decided, and the counts no longer say what waits"
        );
        let mut waits: Vec<usize> = self.all.iter().map(|one| one.waits).collect();
        let mut ready: Vec<No> = (0..self.all.len()).filter(|no| self.all[*no].is_needed && waits[*no] == 0).collect();
        while let Some(no) = ready.pop() {
            for (behind, is_need) in &self.all[no].behind {
                if *is_need && waits[*behind] > 0 {
                    waits[*behind] -= 1;
                    if waits[*behind] == 0 {
                        ready.push(*behind);
                    }
                }
            }
        }
        let left = self.all.iter().enumerate().filter(|(no, one)| one.is_needed && waits[*no] > 0);
        left.map(|(no, one)| {
            let needs = one.unit.needs.iter().filter_map(|need| self.by_name.get(need));
            let open = needs.copied().find(|other| waits[*other] > 0 && !self.made(no, *other));
            (one.unit.unit.as_str(), open.map_or("", |open| self.all[open].unit.unit.as_str()))
        })
        .next()
    }
}

#[cfg(test)]
mod tests {
    use super::Plan;
    use crate::message::Unit;
    use std::collections::BTreeMap;

    fn unit(json: &str) -> Unit {
        serde_json::from_str(json).expect(json)
    }

    fn plan() -> Plan {
        let mut plan = Plan::default();
        let units = vec![unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b","needs":["a"]}"#)];
        plan.add(None, &units, &BTreeMap::new(), |_| true).expect("the plan takes the two units");
        plan
    }

    #[test]
    fn there_is_no_circle_where_one_unit_needs_the_other() {
        assert_eq!(plan().circle(), None);
    }

    /// The counts that `circle` walks are the ones from the list. Once a unit is decided they no longer say what waits
    /// for what, and the answer would be about another plan than the one that is going to run.
    #[test]
    #[should_panic(expected = "after a unit was decided")]
    fn the_circle_is_not_looked_for_after_a_unit_was_decided() {
        let mut plan = plan();
        assert_eq!(plan.take(false, usize::MAX).len(), 1, "only `a` is ready");
        plan.circle();
    }

    #[test]
    fn a_plan_is_out_of_order_once_a_unit_is_taken_early_or_where_one_makes_others() {
        let mut plan = plan();
        for unit in ["a", "b"] {
            assert_eq!(plan.take(true, 1).len(), 1);
            plan.settle(unit, true).expect(unit);
        }
        assert!(plan.take(true, 1).is_empty() && plan.is_in_order());
        let mut plan = Plan::default();
        plan.add(None, &[unit(r#"{"unit":"a","makes":true}"#)], &BTreeMap::new(), |_| true).expect("it takes the unit");
        assert!(!plan.is_in_order());
        // Each of two units turned out to read from the other, so one is taken before the other has its end.
        let mut plan = Plan::default();
        let reads = [("a", "b"), ("b", "a")].map(|(one, other)| (one.to_owned(), [other.to_owned()].into()));
        let units = [unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b"}"#)];
        plan.add(None, &units, &BTreeMap::from(reads), |_| true).expect("it takes the units");
        assert!(plan.take(false, 1).is_empty() && plan.is_in_order());
        assert!(plan.take(true, 1).len() == 1 && !plan.is_in_order());
    }

    /// `a` and `b` turned out to read from each other, so both are ready where nothing runs, and `b` is ready a second time
    /// once `a` has its end. Taken one at a time, the second `b` must not look like the end of all: `c` is ready as well.
    #[test]
    fn a_unit_that_is_ready_twice_hides_no_other_one() {
        let mut plan = Plan::default();
        let units = vec![unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b"}"#), unit(r#"{"unit":"c","needs":["a"]}"#)];
        let reads = [("a", "b"), ("b", "a")].map(|(one, other)| (one.to_owned(), [other.to_owned()].into()));
        plan.add(None, &units, &BTreeMap::from(reads), |_| true).expect("the plan takes the three units");
        let mut taken = Vec::new();
        while let Some(unit) = plan.take(true, 1).pop() {
            taken.push(unit.unit.clone());
            if unit.unit == "a" {
                plan.settle("a", true).expect("a");
            }
        }
        assert_eq!(taken, ["a", "b", "c"]);
    }
}
