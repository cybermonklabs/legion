package specform

import . "regexp" // want `^regexguard: import \. "regexp" builds a pattern through a name of no package, which the guard cannot read: import regexp under its name and build each pattern through wordRegexp$`

// dotted is built through the dot import.
var dotted = MustCompile(`\bx`)
