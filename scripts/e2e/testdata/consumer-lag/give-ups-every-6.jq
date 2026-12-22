# Eleven give-ups on the GitHub consumer at one every 6 minutes (minutes 700 to 760): no two samples
# less than 60 minutes apart differ by more than 10.
include "samples"; github_give_ups(steps_by(.; [range(0; 11) | 700 + . * 6]))
