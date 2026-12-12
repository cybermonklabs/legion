export const SYSTEMCTL_USER_MANAGER =
  '#!/bin/sh\n[ "$#" = 2 ] && [ "$1" = --user ] && [ "$2" = show-environment ]\n';
