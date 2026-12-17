#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

DAEMON_UNIT="sys-monitor.service"
SYSTEMD_RUN_DIR="${SYSTEMD_RUN_DIR:-/run/systemd/system}"

die() {
  local message
  message="${1:-Unexpected failure}"
  printf "Error: %s\n" "${message}" >&2
  exit 1
}

warn() {
  printf "Warning: %s\n" "$1" >&2
}

usage() {
  printf "Usage: %s [OPTIONS] [ACTION] [PREVIOUS_VERSION]\n" "$0"
  printf "Post-installation service registration for sys-monitor.\n"
  printf "Options:\n"
  printf "  -h, --help    Display usage instructions\n"
  printf "Actions:\n"
  printf "  configure     Reload systemd; restart the daemon when it replaced an older version\n"
  printf "  abort-*       Reload systemd and leave the services untouched\n"
  printf "Nothing is enabled or started after the first installation: the administrator\n"
  printf "enables sys-monitor.service and sys-monitor-health.timer after writing the configuration.\n"
}

cleanup() {
  trap - EXIT INT TERM
}

check_systemd_active() {
  local active
  active="no"
  test -d "${SYSTEMD_RUN_DIR}" && command -v systemctl >/dev/null 2>&1 && active="yes"
  printf "%s" "${active}"
}

sync_systemd() {
  local restart_daemon
  local systemd_state
  restart_daemon="${1:-no}"
  systemd_state="$(check_systemd_active)"
  case "${systemd_state}" in
  yes)
    systemctl daemon-reload >/dev/null 2>&1 || warn "systemd could not reload its units"
    case "${restart_daemon}" in
    yes)
      if systemctl is-active --quiet "${DAEMON_UNIT}" 2>/dev/null; then
        systemctl restart "${DAEMON_UNIT}" >/dev/null 2>&1 || warn "${DAEMON_UNIT} could not be restarted"
      fi
      ;;
    *)
      ;;
    esac
    ;;
  *)
    ;;
  esac
}

replaced_older_version() {
  local first_arg
  local previous_version
  first_arg="${1:-}"
  previous_version="${2:-}"

  case "${first_arg}" in
  configure)
    case "${previous_version}" in
    "")
      printf "no"
      ;;
    *)
      printf "yes"
      ;;
    esac
    ;;
  [0-9]*)
    printf "yes"
    ;;
  *)
    printf "no"
    ;;
  esac
}

main() {
  case "${TRACE:-0}" in
  1)
    set -x
    ;;
  *)
    ;;
  esac

  local first_arg
  first_arg="${1:-}"

  case "${first_arg}" in
  -h | --help)
    usage
    cleanup
    return 0
    ;;
  "" | abort-remove | abort-deconfigure | abort-upgrade)
    sync_systemd "no"
    ;;
  configure | [0-9]*)
    local restart_flag
    restart_flag="$(replaced_older_version "$@")"
    sync_systemd "${restart_flag}"
    ;;
  *)
    die "Invalid argument: ${first_arg}"
    ;;
  esac

  cleanup
  return 0
}

case "${BASH_SOURCE[0]}" in
"${0}" | "${BASH_SOURCE_OVERRIDE:-}")
  trap cleanup EXIT INT TERM
  main "$@"
  ;;
*)
  ;;
esac
