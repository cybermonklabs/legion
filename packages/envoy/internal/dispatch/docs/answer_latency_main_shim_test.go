package docs

// documentAnswerStartMessage stands for contracts.DocumentAnswerStartMessage, which main's
// contracts package does not declare. Main's server never writes this payload, so each answer the
// measurement reads here has marker=false and is timed to its SyncStep2.
const documentAnswerStartMessage = "dispatch.answer_start"
