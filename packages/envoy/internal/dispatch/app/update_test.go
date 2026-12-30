package app_test

import "flag"

var updateFixtures = flag.Bool("update", false, "write observed fixture data; required-members capture needs -server-bin and TEST_UNDECLARED_OUTPUTS_DIR")
