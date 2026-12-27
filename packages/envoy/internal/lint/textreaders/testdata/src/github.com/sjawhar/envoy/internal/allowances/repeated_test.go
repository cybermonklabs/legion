package allowances

var repeated = `msg="dispatch: listening" OR msg="dispatch: listening"` // want `a read beyond the 1 its entry`
