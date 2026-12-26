# shellcheck shell=bash

pg_url_run() {
  local pg_url_xtrace="" pg_url_status=0 pg_url_split_url pg_url_split_password pg_url_split_given pg_url_service_flags
  [[ $- != *x* ]] || { pg_url_xtrace=1 && { set +x; } 2>/dev/null; }
  if pg_url_split_into "$1"; then
    shift
    if [ "$pg_url_split_given" = true ]; then
      pg_url_service_flags="$(declare -p PGSERVICE 2>/dev/null)" || pg_url_service_flags=""
      pg_url_service_flags="${pg_url_service_flags#declare -}"
      if [ "${PGSERVICE+x}" = x ] && [[ "${pg_url_service_flags%% *}" == *x* ]]; then
        pg_url_refuse "a URL password and PGSERVICE cannot be used together"
        pg_url_status=2
      else
        PGPASSWORD="$pg_url_split_password" "$1" "$pg_url_split_url" "${@:2}" || pg_url_status=$?
      fi
    else
      "$1" "$pg_url_split_url" "${@:2}" || pg_url_status=$?
    fi
  else
    pg_url_status=$?
  fi
  [ -z "$pg_url_xtrace" ] || set -x
  return "$pg_url_status"
}

pg_url_without_password() {
  local pg_url_xtrace="" pg_url_status=0 pg_url_split_url pg_url_split_password pg_url_split_given
  [[ $- != *x* ]] || { pg_url_xtrace=1 && { set +x; } 2>/dev/null; }
  if pg_url_split_into "$1"; then
    printf '%s\n' "$pg_url_split_url"
  else
    pg_url_status=$?
  fi
  [ -z "$pg_url_xtrace" ] || set -x
  return "$pg_url_status"
}

pg_url_split_into() {
  local LC_ALL=C
  local url="$1" scheme rest credentials user="" location tail head query param key kept="" removed=false more=false kept_given=false service=false
  local empty_param=false
  pg_url_split_password=""
  pg_url_split_given=false
  case "$url" in
    postgres://* | postgresql://*) ;;
    *)
      pg_url_refuse "it is not a postgres:// or postgresql:// URL"
      return 2
      ;;
  esac
  scheme="${url%%://*}://"
  rest="${url#*://}"
  local before_query="${rest%%\?*}"
  if [[ "$before_query" == */* && "${before_query#*/}" == *@* ]]; then
    pg_url_refuse "an @ sits between the first / and the ?"
    return 2
  fi
  location="$rest"
  if [[ "${rest%%/*}" == *@* ]]; then
    credentials="${rest%%@*}"
    if [[ "${credentials%%:*}" == *\?* ||
      ( "$credentials" == *\?* && "${credentials#*\?}" == *[\&=]* ) ]]; then
      pg_url_refuse "a raw ? before @ makes the user information ambiguous; encode it as %3F"
      return 2
    fi
    location="${rest#*@}"
    user="$credentials@"
    if [[ "$credentials" == *:* && -n "${credentials#*:}" ]]; then
      if [[ "${credentials#*:}" == *[!\ ]" "*[!\ ]* ]]; then
        pg_url_refuse "its password holds an interior raw space; encode it as %20"
        return 2
      fi
      if ! pg_url_decode pg_url_split_password "${credentials#*:}"; then
        pg_url_refuse "its password holds a % that starts no %XX escape, or %00"
        return 2
      fi
      user="${credentials%%:*}@"
      pg_url_split_given=true
    fi
  fi
  if [[ "${location%%[/?]*}" == *@* ]]; then
    pg_url_refuse "a host holds a raw @"
    return 2
  fi
  tail="$location"
  while :; do
    if [[ "$tail" == \[* ]]; then
      if [[ "$tail" != *]* ]]; then
        pg_url_refuse "a host's [ has no ]"
        return 2
      fi
      tail="${tail#*]}"
    else
      tail="${tail#"${tail%%[:/?,]*}"}"
    fi
    if [[ "$tail" == :* ]]; then
      tail="${tail#:}"
      tail="${tail#"${tail%%[/?,]*}"}"
    fi
    if [[ "$tail" == ,* ]]; then
      tail="${tail#,}"
      continue
    fi
    break
  done
  case "$tail" in
    "" | /* | \?*) ;;
    *)
      pg_url_refuse "a host's ] is followed by something other than :, /, ? or ,"
      return 2
      ;;
  esac
  if [[ "$tail" == /* ]]; then
    tail="${tail#"${tail%%\?*}"}"
  fi
  head="${location%"$tail"}"
  query="${tail#\?}"
  while [ -n "$query" ] || [ "$more" = true ]; do
    param="${query%%&*}"
    if [[ "$query" == *\&* ]]; then query="${query#*&}"; more=true; else query=""; more=false; fi
    if [ -z "$param" ] && [ "$more" = true ]; then empty_param=true; fi
    key=""
    if [[ "$param" == *=* ]] && pg_url_decode key "${param%%=*}" && [ "$key" = sslpassword ]; then
      pg_url_refuse "sslpassword cannot be passed separately from the URL"
      return 2
    fi
    if [[ "$param" == *=* ]] && [ "$key" = service ]; then service=true; fi
    if [[ "$param" == *=* ]] && [ "$key" = password ]; then
      if [[ "${param#*=}" == *=* ]]; then
        pg_url_refuse "its query string's password holds a raw =; encode it as %3D"
        return 2
      fi
      if [[ "${param#*=}" == *[!\ ]" "*[!\ ]* ]]; then
        pg_url_refuse "its query string's password holds an interior raw space; encode it as %20"
        return 2
      fi
      if ! pg_url_decode pg_url_split_password "${param#*=}"; then
        pg_url_refuse "its query string's password holds a % that starts no %XX escape, or %00"
        return 2
      fi
      pg_url_split_given=true
      removed=true
    else
      if [ "$kept_given" = true ]; then kept+="&"; fi
      kept+="$param"
      kept_given=true
    fi
  done
  if [ "$pg_url_split_given" = true ] && [ "$service" = true ]; then
    pg_url_refuse "a URL password and a service cannot be used together"
    return 2
  fi
  if [ "$removed" = true ]; then
    if [ "$empty_param" = true ]; then
      pg_url_refuse "its query string holds an empty parameter"
      return 2
    fi
    tail=""
    if [ "$kept_given" = true ]; then tail="?$kept"; fi
  fi
  rest="$user$head$tail"
  if [ -z "$user" ] && [[ "${rest%%/*}" == *@* ]]; then
    pg_url_refuse "removing its password changes its authority"
    return 2
  fi
  pg_url_split_url="$scheme$user$head$tail"
}

pg_url_decode() {
  local pg_url_decode_in="$2" pg_url_decode_out="" pg_url_decode_byte
  pg_url_decode_in="${pg_url_decode_in#"${pg_url_decode_in%%[! ]*}"}"
  pg_url_decode_in="${pg_url_decode_in%"${pg_url_decode_in##*[! ]}"}"
  while [[ "$pg_url_decode_in" == *%* ]]; do
    pg_url_decode_out+="${pg_url_decode_in%%\%*}"
    pg_url_decode_in="${pg_url_decode_in#*%}"
    if [[ "${pg_url_decode_in:0:2}" != [0123456789ABCDEFabcdef][0123456789ABCDEFabcdef] ||
      "${pg_url_decode_in:0:2}" == 00 ]]; then
      return 1
    fi
    printf -v pg_url_decode_byte '%b' "\\x${pg_url_decode_in:0:2}"
    pg_url_decode_out+="$pg_url_decode_byte"
    pg_url_decode_in="${pg_url_decode_in:2}"
  done
  printf -v "$1" '%s' "$pg_url_decode_out$pg_url_decode_in"
}

pg_url_refuse() {
  printf '%s: refused a Postgres URL: %s (the URL is not printed)\n' "${0##*/}" "$1" >&2
}
