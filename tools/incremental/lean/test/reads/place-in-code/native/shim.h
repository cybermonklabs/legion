// How long the place of the project is. What the compile makes holds that number, and the text of the place is in no
// output: a look for that text finds nothing, and yet the output of one checkout is no output of another.
#define SHIM_TEXT(x) #x
#define SHIM_PLACE(x) SHIM_TEXT(x)
#define shim_value(n) ((unsigned)((n) + (unsigned)(sizeof(SHIM_PLACE(ROOT)) - 1)))
