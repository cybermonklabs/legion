package docs

// twoStep spells the rule as a fixture does on purpose.
const twoStep = `select coalesce(a.asked_of, i.assignee) from asks a` // allowed: a test file is outside the rule
