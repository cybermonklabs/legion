package natsgrant

import "time"

// PrivateProjectsCopiesEvery is how often a Dispatch process asks for the state of the private-projects
// bucket's copies while a project goes private.
const PrivateProjectsCopiesEvery = 2 * time.Second

// PrivateProjectsCopiesSilence is the longest that process goes without an answer and still takes no
// message server to have hung.
const PrivateProjectsCopiesSilence = 10 * time.Second
