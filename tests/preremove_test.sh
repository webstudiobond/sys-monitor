#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

set_up() {
  source ./scripts/preremove.sh
}

test_preremove_help_short() {
  local output
  output="$(main -h)"
  assert_contains "Pre-removal service de-registration for sys-monitor." "${output}"
}

test_preremove_help_long() {
  local output
  output="$(main --help)"
  assert_contains "Pre-removal service de-registration for sys-monitor." "${output}"
}

test_preremove_invalid_arg() {
  local exit_code
  set +e
  (
    main invalid-action
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_preremove_die_default() {
  local exit_code
  set +e
  (
    die
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_preremove_trace() {
  (
    TRACE=1 main upgrade
  )
  assert_successful_code
}

test_preremove_upgrade_without_systemd() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" main upgrade
  )
  assert_successful_code
}

test_preremove_upgrade_keeps_units_with_systemd() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"
  (
    systemctl() {
      printf '%s\n' "$*" >>"${log}"
      return 0
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main upgrade 2.0.0
    SYSTEMD_RUN_DIR="${tmp_run}" main failed-upgrade
    systemctl >/dev/null
  )
  assert_successful_code
  assert_file_not_contains "${log}" "stop"
  assert_file_not_contains "${log}" "disable"
  rm -rf "${tmp_run}" "${log}"
}

test_preremove_remove_without_systemd() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" main remove
  )
  assert_successful_code
}

test_preremove_remove_stops_and_disables_units() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"
  (
    systemctl() {
      printf '%s\n' "$*" >>"${log}"
      case "${1:-}" in
      is-active)
        printf 'active\n'
        return 0
        ;;
      *)
        return 0
        ;;
      esac
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main remove
    systemctl >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "stop sys-monitor-health.timer"
  assert_file_contains "${log}" "disable sys-monitor-health.timer"
  assert_file_contains "${log}" "stop sys-monitor-health.service"
  assert_file_not_contains "${log}" "disable sys-monitor-health.service"
  assert_file_contains "${log}" "stop sys-monitor.service"
  assert_file_contains "${log}" "disable sys-monitor.service"
  rm -rf "${tmp_run}" "${log}"
}

test_preremove_remove_stops_activating_units() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"
  (
    systemctl() {
      printf '%s\n' "$*" >>"${log}"
      case "${1:-}" in
      is-active)
        printf 'activating\n'
        return 3
        ;;
      is-enabled)
        return 1
        ;;
      *)
        return 0
        ;;
      esac
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main remove
    systemctl >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "stop sys-monitor-health.timer"
  assert_file_contains "${log}" "stop sys-monitor-health.service"
  assert_file_contains "${log}" "stop sys-monitor.service"
  assert_file_not_contains "${log}" "disable"
  rm -rf "${tmp_run}" "${log}"
}

test_preremove_remove_skips_inactive_units() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"
  (
    systemctl() {
      printf '%s\n' "$*" >>"${log}"
      case "${1:-}" in
      is-active)
        printf 'inactive\n'
        return 3
        ;;
      is-enabled)
        return 1
        ;;
      *)
        return 0
        ;;
      esac
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main remove
    systemctl >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "is-active sys-monitor-health.timer"
  assert_file_contains "${log}" "is-active sys-monitor-health.service"
  assert_file_contains "${log}" "is-active sys-monitor.service"
  assert_file_contains "${log}" "is-enabled --quiet sys-monitor.service"
  assert_file_not_contains "${log}" "stop"
  assert_file_not_contains "${log}" "disable"
  rm -rf "${tmp_run}" "${log}"
}

test_preremove_actions() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" main 1
    SYSTEMD_RUN_DIR="${non_existent_dir}" main 2
    SYSTEMD_RUN_DIR="${non_existent_dir}" main 0
    SYSTEMD_RUN_DIR="${non_existent_dir}" main ""
    SYSTEMD_RUN_DIR="${non_existent_dir}" main deconfigure
    SYSTEMD_RUN_DIR="${non_existent_dir}" main failed-upgrade
  )
  assert_successful_code
}

test_preremove_warns_when_units_survive_removal() {
  local tmp_run
  local output
  local expected
  tmp_run="$(mktemp -d)"
  expected="Warning: sys-monitor-health.timer could not be stopped
Warning: sys-monitor-health.timer could not be disabled
Warning: sys-monitor-health.service could not be stopped
Warning: sys-monitor.service could not be stopped
Warning: sys-monitor.service could not be disabled"
  output="$(
    systemctl() {
      case "${1:-}" in
      is-active)
        printf 'active\n'
        return 0
        ;;
      stop | disable)
        return 1
        ;;
      *)
        return 0
        ;;
      esac
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main remove 2>&1
    systemctl >/dev/null
  )"
  assert_equals "${expected}" "${output}"
  rm -rf "${tmp_run}"
}

test_preremove_entrypoint_execution() {
  local output
  output="$(
    export BASH_SOURCE_OVERRIDE="./scripts/preremove.sh"
    source ./scripts/preremove.sh --help
  )"
  assert_contains "Pre-removal service de-registration for sys-monitor." "${output}"
}
