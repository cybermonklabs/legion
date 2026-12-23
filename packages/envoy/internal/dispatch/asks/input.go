package asks

// InputUnits is the most UTF-16 code units a write takes for an ask's question or an approval
// request's summary. Rows written before the cap hold longer ones, which reads still serve.
const InputUnits = 1000
