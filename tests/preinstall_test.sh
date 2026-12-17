#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

set_up() {
  source ./scripts/preinstall.sh
}

test_preinstall_help_short() {
  local output
  output="$(main -h)"
  assert_contains "Pre-installation environment validation and account setup for sys-monitor." "${output}"
}

test_preinstall_help_long() {
  local output
  output="$(main --help)"
  assert_contains "Pre-installation environment validation and account setup for sys-monitor." "${output}"
}

test_preinstall_die_default() {
  local exit_code
  set +e
  (
    die
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_preinstall_missing_requirements() {
  local empty_dir
  local exit_code
  empty_dir="$(mktemp -d)"
  set +e
  (
    PATH="${empty_dir}" main install
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
  rm -rf "${empty_dir}"
}

test_preinstall_creates_account_when_missing() {
  local log
  log="$(mktemp)"
  (
    journalctl() {
      return 0
    }
    systemctl() {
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
    groupadd() {
      printf 'groupadd %s\n' "$*" >>"${log}"
      return 0
    }
    useradd() {
      printf 'useradd %s\n' "$*" >>"${log}"
      return 0
    }
    main install
    journalctl >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "groupadd --system sys-monitor"
  assert_file_contains "${log}" "useradd --system --gid sys-monitor --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin sys-monitor"
  rm -f "${log}"
}

test_preinstall_skips_existing_account_on_upgrade() {
  local log
  log="$(mktemp)"
  (
    journalctl() {
      return 0
    }
    systemctl() {
      return 0
    }
    getent() {
      printf 'getent %s\n' "$*" >>"${log}"
      return 0
    }
    groupadd() {
      printf 'groupadd %s\n' "$*" >>"${log}"
      return 0
    }
    useradd() {
      printf 'useradd %s\n' "$*" >>"${log}"
      return 0
    }
    main upgrade
    main abort-upgrade
    main ""
    main reconfigure
    journalctl >/dev/null
    systemctl >/dev/null
    getent passwd root >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  )
  assert_successful_code
  assert_file_contains "${log}" "getent group sys-monitor"
  assert_file_contains "${log}" "getent passwd sys-monitor"
  assert_file_not_contains "${log}" "groupadd --system"
  assert_file_not_contains "${log}" "useradd --system"
  rm -f "${log}"
}

test_preinstall_creates_user_when_group_exists() {
  local log
  log="$(mktemp)"
  (
    journalctl() {
      return 0
    }
    systemctl() {
      return 0
    }
    getent() {
      case "${1:-}" in
      group)
        return 0
        ;;
      *)
        return 2
        ;;
      esac
    }
    groupadd() {
      printf 'groupadd %s\n' "$*" >>"${log}"
      return 0
    }
    useradd() {
      printf 'useradd %s\n' "$*" >>"${log}"
      return 0
    }
    main install
    journalctl >/dev/null
    systemctl >/dev/null
    getent group sys-monitor >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  )
  assert_successful_code
  assert_file_not_contains "${log}" "groupadd --system"
  assert_file_contains "${log}" "useradd --system --gid sys-monitor --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin sys-monitor"
  rm -f "${log}"
}

test_preinstall_fails_when_groupadd_or_useradd_fails() {
  local exit_code
  set +e
  (
    journalctl() {
      return 0
    }
    systemctl() {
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
    groupadd() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 1
        ;;
      esac
    }
    useradd() {
      return 0
    }
    main install
    journalctl >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"

  set +e
  (
    journalctl() {
      return 0
    }
    systemctl() {
      return 0
    }
    getent() {
      case "${1:-}" in
      group)
        return 0
        ;;
      *)
        return 2
        ;;
      esac
    }
    groupadd() {
      return 0
    }
    useradd() {
      case "${1:-}" in
      "")
        return 0
        ;;
      *)
        return 1
        ;;
      esac
    }
    main install
    journalctl >/dev/null
    systemctl >/dev/null
    getent group >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  ) >/dev/null 2>&1
  exit_code=$?
  set -e
  assert_equals "1" "${exit_code}"
}

test_preinstall_trace() {
  (
    journalctl() {
      return 0
    }
    systemctl() {
      return 0
    }
    getent() {
      return 0
    }
    groupadd() {
      return 0
    }
    useradd() {
      return 0
    }
    TRACE=1 main install
    journalctl >/dev/null
    systemctl >/dev/null
    getent >/dev/null
    groupadd >/dev/null
    useradd >/dev/null
  )
  assert_successful_code
}

test_preinstall_entrypoint_execution() {
  local output
  output="$(
    export BASH_SOURCE_OVERRIDE="./scripts/preinstall.sh"
    source ./scripts/preinstall.sh --help
  )"
  assert_contains "Pre-installation environment validation and account setup for sys-monitor." "${output}"
}
