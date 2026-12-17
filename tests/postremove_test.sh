#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

set_up() {
  source ./scripts/postremove.sh
}

test_postremove_help_short() {
  local output
  output="$(main -h)"
  assert_contains "Post-removal cleanup and systemd daemon reload for sys-monitor." "${output}"
}

test_postremove_help_long() {
  local output
  output="$(main --help)"
  assert_contains "Post-removal cleanup and systemd daemon reload for sys-monitor." "${output}"
}

test_postremove_invalid_arg() {
  local exit_code
  set +e
  (
    main invalid-action
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_postremove_die_default() {
  local exit_code
  set +e
  (
    die
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_postremove_trace() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" TRACE=1 main remove
  )
  assert_successful_code
}

test_postremove_without_systemd() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" main remove
  )
  assert_successful_code
}

test_postremove_with_systemd() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"
  (
    systemctl() {
      printf '%s\n' "$*" >>"${log}"
      return 0
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main remove
    systemctl >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "daemon-reload"
  assert_file_contains "${log}" "reset-failed sys-monitor.service sys-monitor-health.service sys-monitor-health.timer"
  rm -rf "${tmp_run}" "${log}"
}

test_postremove_ignores_environment_path_overrides() {
  local sentinel
  sentinel="$(mktemp -d)"
  (
    export CONFIG_DIR="${sentinel}"
    export STATE_DIR="${sentinel}"
    export DOC_DIR="${sentinel}"
    export DAEMON_FILE="${sentinel}/keep"
    export HEALTH_SERVICE_FILE="${sentinel}/keep"
    export HEALTH_TIMER_FILE="${sentinel}/keep"
    source ./scripts/postremove.sh
    assert_equals "/etc/sys-monitor" "${CONFIG_DIR}"
    assert_equals "/var/lib/sys-monitor" "${STATE_DIR}"
    assert_equals "/usr/share/doc/sys-monitor" "${DOC_DIR}"
    assert_equals "/etc/systemd/system/sys-monitor.service" "${DAEMON_FILE}"
    assert_equals "/etc/systemd/system/sys-monitor-health.service" "${HEALTH_SERVICE_FILE}"
    assert_equals "/etc/systemd/system/sys-monitor-health.timer" "${HEALTH_TIMER_FILE}"
  )
  assert_directory_exists "${sentinel}"
  rm -rf "${sentinel}"
}

test_postremove_purge_order_and_account_cleanup() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"

  (
    path_state() {
      printf "yes"
    }
    rm() {
      test $# -eq 0 && return 0
      printf 'rm %s\n' "$*" >>"${log}"
      return 0
    }
    systemctl() {
      test $# -eq 0 && return 0
      printf 'systemctl %s\n' "$*" >>"${log}"
      return 0
    }
    getent() {
      return 0
    }
    userdel() {
      test $# -eq 0 && return 0
      printf 'userdel %s\n' "$*" >>"${log}"
      return 0
    }
    groupdel() {
      test $# -eq 0 && return 0
      printf 'groupdel %s\n' "$*" >>"${log}"
      return 0
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main purge
    path_state >/dev/null
    rm >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    userdel >/dev/null
    groupdel >/dev/null
  )
  assert_successful_code

  local expected
  expected="rm -rf -- /etc/sys-monitor
rm -rf -- /var/lib/sys-monitor
rm -rf -- /usr/share/doc/sys-monitor
rm -f -- /etc/systemd/system/sys-monitor.service
rm -f -- /etc/systemd/system/sys-monitor-health.service
rm -f -- /etc/systemd/system/sys-monitor-health.timer
systemctl daemon-reload
systemctl reset-failed sys-monitor.service sys-monitor-health.service sys-monitor-health.timer
userdel sys-monitor
groupdel sys-monitor"
  local actual
  actual="$(grep -v '^$' "${log}")"
  assert_equals "${expected}" "${actual}"

  rm -rf "${tmp_run}" "${log}"
}

test_postremove_purge_skips_missing_paths_and_account() {
  local tmp_run
  local log
  tmp_run="$(mktemp -d)"
  log="$(mktemp)"

  (
    path_state() {
      printf "no"
    }
    rm() {
      test $# -eq 0 && return 0
      printf 'rm %s\n' "$*" >>"${log}"
      return 0
    }
    systemctl() {
      test $# -eq 0 && return 0
      printf 'systemctl %s\n' "$*" >>"${log}"
      return 0
    }
    getent() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 2
        ;;
      esac
    }
    userdel() {
      test $# -eq 0 && return 0
      printf 'userdel %s\n' "$*" >>"${log}"
      return 0
    }
    groupdel() {
      test $# -eq 0 && return 0
      printf 'groupdel %s\n' "$*" >>"${log}"
      return 0
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main purge
    path_state >/dev/null
    rm >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    userdel >/dev/null
    groupdel >/dev/null
  )
  assert_successful_code
  assert_file_not_contains "${log}" "rm "
  assert_file_contains "${log}" "systemctl daemon-reload"
  assert_file_not_contains "${log}" "userdel "
  assert_file_not_contains "${log}" "groupdel "

  rm -rf "${tmp_run}" "${log}"
}

test_postremove_remove_helpers_handle_real_paths_and_broken_symlinks() {
  local tmp_dir
  tmp_dir="$(mktemp -d)"
  local target_dir="${tmp_dir}/cfg"
  local target_file="${tmp_dir}/unit.service"
  local broken_link="${tmp_dir}/broken.service"

  mkdir -p "${target_dir}"
  touch "${target_dir}/config.json" "${target_file}"
  ln -s "${tmp_dir}/nonexistent" "${broken_link}"

  remove_directory "${target_dir}"
  remove_file "${target_file}"
  remove_file "${broken_link}"

  assert_file_not_exists "${target_dir}"
  assert_file_not_exists "${target_file}"
  if test -L "${broken_link}"; then
    fail "expected broken symlink to be removed"
  fi

  rm -rf "${tmp_dir}"
}

test_postremove_purge_warns_when_removals_fail() {
  local tmp_run
  local output
  local expected
  tmp_run="$(mktemp -d)"

  expected="Warning: /etc/sys-monitor could not be removed
Warning: /var/lib/sys-monitor could not be removed
Warning: /usr/share/doc/sys-monitor could not be removed
Warning: /etc/systemd/system/sys-monitor.service could not be removed
Warning: /etc/systemd/system/sys-monitor-health.service could not be removed
Warning: /etc/systemd/system/sys-monitor-health.timer could not be removed
Warning: systemd could not reload its units
Warning: user sys-monitor could not be removed
Warning: group sys-monitor could not be removed"

  output="$(
    path_state() {
      printf "yes"
    }
    rm() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 1
        ;;
      esac
    }
    systemctl() {
      case "${1:-}" in
      daemon-reload)
        return 1
        ;;
      *)
        return 0
        ;;
      esac
    }
    getent() {
      return 0
    }
    userdel() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 1
        ;;
      esac
    }
    groupdel() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 1
        ;;
      esac
    }
    SYSTEMD_RUN_DIR="${tmp_run}" main purge 2>&1
    path_state >/dev/null
    rm >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    userdel >/dev/null
    groupdel >/dev/null
  )"
  assert_equals "${expected}" "${output}"

  rm -rf "${tmp_run}"
}

test_postremove_purge_handles_missing_getent() {
  local empty_dir
  empty_dir="$(mktemp -d)"
  (
    path_state() {
      printf "no"
    }
    SYSTEMD_RUN_DIR="${empty_dir}/absent" PATH="${empty_dir}" main purge
    path_state >/dev/null
  )
  assert_successful_code
  rm -rf "${empty_dir}"
}

test_postremove_actions() {
  local non_existent_dir
  non_existent_dir="$(mktemp -d)"
  rm -rf "${non_existent_dir}"
  (
    SYSTEMD_RUN_DIR="${non_existent_dir}" main 0
    SYSTEMD_RUN_DIR="${non_existent_dir}" main 1
    SYSTEMD_RUN_DIR="${non_existent_dir}" main ""
    SYSTEMD_RUN_DIR="${non_existent_dir}" main upgrade
    SYSTEMD_RUN_DIR="${non_existent_dir}" main failed-upgrade
    SYSTEMD_RUN_DIR="${non_existent_dir}" main abort-install
    SYSTEMD_RUN_DIR="${non_existent_dir}" main abort-upgrade
    SYSTEMD_RUN_DIR="${non_existent_dir}" main disappear
  )
  assert_successful_code
}

test_postremove_warns_when_reload_fails() {
  local tmp_run
  local output
  tmp_run="$(mktemp -d)"
  output="$(
    systemctl() {
      case "${1:-}" in
      daemon-reload)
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
  assert_equals "Warning: systemd could not reload its units" "${output}"
  rm -rf "${tmp_run}"
}

test_postremove_entrypoint_execution() {
  local output
  output="$(
    export BASH_SOURCE_OVERRIDE="./scripts/postremove.sh"
    source ./scripts/postremove.sh --help
  )"
  assert_contains "Post-removal cleanup and systemd daemon reload for sys-monitor." "${output}"
}
