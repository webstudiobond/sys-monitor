#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

SERVICE_USER="sys-monitor"
SERVICE_GROUP="sys-monitor"

die() {
  local message
  message="${1:-Unexpected failure}"
  printf "Error: %s\n" "${message}" >&2
  exit 1
}

usage() {
  printf "Usage: %s [OPTIONS] [ACTION] [OLD_VERSION]\n" "$0"
  printf "Pre-installation environment validation and account setup for sys-monitor.\n"
  printf "Options:\n"
  printf "  -h, --help    Display usage instructions\n"
  printf "Actions:\n"
  printf "  install        Validate the host and create the sys-monitor service account\n"
  printf "  upgrade        Validate the host and ensure the sys-monitor service account exists\n"
  printf "  abort-upgrade  Validate the host after an aborted upgrade\n"
}

cleanup() {
  trap - EXIT INT TERM
}

require_command() {
  local name
  name="$1"
  if ! command -v "${name}" >/dev/null 2>&1; then
    die "${name} is required but was not found in PATH"
  fi
}

check_requirements() {
  require_command "journalctl"
  require_command "systemctl"
  require_command "getent"
  require_command "groupadd"
  require_command "useradd"
}

ensure_service_account() {
  if ! getent group "${SERVICE_GROUP}" >/dev/null 2>&1; then
    groupadd --system "${SERVICE_GROUP}" || die "Failed to create system group ${SERVICE_GROUP}"
  fi
  if ! getent passwd "${SERVICE_USER}" >/dev/null 2>&1; then
    useradd --system --gid "${SERVICE_GROUP}" --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "${SERVICE_USER}" || die "Failed to create system user ${SERVICE_USER}"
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

  local first_arg
  first_arg="${1:-}"

  case "${first_arg}" in
  -h | --help)
    usage
    cleanup
    return 0
    ;;
  *)
    check_requirements
    ensure_service_account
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
