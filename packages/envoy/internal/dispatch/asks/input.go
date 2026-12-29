package asks

// InputUnits is the most UTF-16 code units an ask's create takes for its question, and an
// approval request for its summary. An edit or a rewording of a question is not held to it, and
// rows written before the cap hold longer questions; reads serve both.
const InputUnits = 1000
