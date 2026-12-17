#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

SYSTEMD_RUN_DIR="${SYSTEMD_RUN_DIR:-/run/systemd/system}"

CONFIG_DIR="/etc/sys-monitor"
STATE_DIR="/var/lib/sys-monitor"
DOC_DIR="/usr/share/doc/sys-monitor"
DAEMON_UNIT="sys-monitor.service"
HEALTH_SERVICE_UNIT="sys-monitor-health.service"
HEALTH_TIMER_UNIT="sys-monitor-health.timer"
DAEMON_FILE="/etc/systemd/system/sys-monitor.service"
HEALTH_SERVICE_FILE="/etc/systemd/system/sys-monitor-health.service"
HEALTH_TIMER_FILE="/etc/systemd/system/sys-monitor-health.timer"
SERVICE_USER="sys-monitor"
SERVICE_GROUP="sys-monitor"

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
  printf "Usage: %s [OPTIONS] [ACTION] [VERSION]\n" "$0"
  printf "Post-removal cleanup and systemd daemon reload for sys-monitor.\n"
  printf "Options:\n"
  printf "  -h, --help    Display usage instructions\n"
  printf "Actions:\n"
  printf "  remove        Reload systemd after the package was removed or upgraded\n"
  printf "  purge         Remove configuration, state, unit files, reload systemd, and remove service account\n"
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

reload_systemd() {
  local systemd_state
  systemd_state="$(check_systemd_active)"
  case "${systemd_state}" in
  yes)
    systemctl daemon-reload >/dev/null 2>&1 || warn "systemd could not reload its units"
    systemctl reset-failed "${DAEMON_UNIT}" "${HEALTH_SERVICE_UNIT}" "${HEALTH_TIMER_UNIT}" >/dev/null 2>&1 || true
    ;;
  *)
    ;;
  esac
}

path_state() {
  local path
  local present
  path="$1"
  present="no"
  if test -e "${path}" || test -L "${path}"; then
    present="yes"
  fi
  printf "%s" "${present}"
}

remove_entry() {
  local mode
  local path
  local present
  mode="$1"
  path="$2"
  present="$(path_state "${path}")"
  case "${present}" in
  yes)
    rm "${mode}" -- "${path}" 2>/dev/null || warn "${path} could not be removed"
    ;;
  *)
    ;;
  esac
}

remove_directory() {
  remove_entry "-rf" "$1"
}

remove_file() {
  remove_entry "-f" "$1"
}

purge_residual_files() {
  remove_directory "${CONFIG_DIR}"
  remove_directory "${STATE_DIR}"
  remove_directory "${DOC_DIR}"
  remove_file "${DAEMON_FILE}"
  remove_file "${HEALTH_SERVICE_FILE}"
  remove_file "${HEALTH_TIMER_FILE}"
}

purge_service_account() {
  if ! command -v getent >/dev/null 2>&1; then
    return 0
  fi
  if getent passwd "${SERVICE_USER}" >/dev/null 2>&1; then
    userdel "${SERVICE_USER}" >/dev/null 2>&1 || warn "user ${SERVICE_USER} could not be removed"
  fi
  if getent group "${SERVICE_GROUP}" >/dev/null 2>&1; then
    groupdel "${SERVICE_GROUP}" >/dev/null 2>&1 || warn "group ${SERVICE_GROUP} could not be removed"
  fi
}

main() {
  case "${TRACE:-0}" in
  1)
    set -x
    ;;
  *)
    ;;
  esac

  local action
  action="${1:-}"

  case "${action}" in
  -h | --help)
    usage
    cleanup
    return 0
    ;;
  purge)
    purge_residual_files
    reload_systemd
    purge_service_account
    ;;
  remove | upgrade | failed-upgrade | abort-install | abort-upgrade | disappear | [0-9]* | "")
    reload_systemd
    ;;
  *)
    die "Invalid argument: ${action}"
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
