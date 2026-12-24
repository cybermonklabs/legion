package specform

import re "regexp"

// keyPattern is built through another name of the package.
var keyPattern, _ = re.Compile(`[A-Z]+-[0-9]+`) // want `^regexguard: re\.Compile builds a pattern outside wordRegexp`

// posixPattern is built with the leftmost-longest match, through the same name.
var posixPattern = re.MustCompilePOSIX(`[a-z]+`) // want `^regexguard: re\.MustCompilePOSIX builds a pattern outside wordRegexp`
