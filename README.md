# sys-monitor

Single-binary monitor for Debian-based systems running systemd. Reports accepted SSH logins, high load, low disk space and inodes, failed units, OOM kills, storage and filesystem errors, filesystems remounted read-only, host reboots, and unsynchronized system clocks to Telegram, Matrix, and ntfy.

Opens no ports. Executes two binaries, `journalctl` and `systemctl`, by absolute path. Reads clock synchronization status over the system D-Bus socket.

## Alerts

| Category | Fires when |
| --- | --- |
| `audit` | `sshd` accepts a login that no whitelist rule matches |
| `load` | The 1-minute load average exceeds `threshold`, confirmed by Pressure Stall Information (PSI) when the kernel exposes it |
| `disk` | A mount reaches `threshold_pct` (used space) or `inode_threshold_pct` (used inodes); re-alerts after `cooldown`, on each `escalation_step_pct` rise, or on each 1% rise at 98% and above. One alert per mount covers whichever resources are over their thresholds. |
| `units` | A watched unit enters `failed` (once per failed invocation, with the last 10 journal lines), or a watched service restarts at least `units.restarts.threshold` times within `units.restarts.window` (`Unit Restarting`) |
| `oom` | The kernel out-of-memory killer kills a process. The first kill after a quiet period is reported in detail; kills that follow within `oom.window` are condensed into one summary |
| `reboot` | The host booted again (every change of the kernel boot ID, with boot time, uptime, and last heartbeat), or a reboot is pending after updates (`/run/reboot-required` or an installed kernel newer than the running one) |
| `storage` | The kernel logs a storage or filesystem error: block I/O errors, ext4 errors and remounts to read-only, journal (JBD2) failures, or a critical device-mapper error; or a configured mount turns read-only. Kernel errors are counted per device and error class and reported in bursts; a read-only filesystem is reported once per transition |
| `ntp` | The system clock stays unsynchronized for `ntp.grace`; re-alerts after `ntp.cooldown`, doubling up to 24 hours (or once per episode when `ntp.cooldown` is `0s`) |
| `healthcheck` | The daemon heartbeat is over 5 minutes old or its state is unreadable; checked hourly by timer |

The `load` alert carries a one-second sample: CPU, memory, swap, disk and network throughput, filesystem usage, PSI, and the top five processes. Repeated `load` alerts back off from `cooldown` to 15 minutes.

The `oom` alert names the victim, its memory, the memory cgroup, and the process that invoked the killer. When a service is killed, its unit usually fails too, so a `units` alert follows.

Restart-loop detection reads `NRestarts` in the same `systemctl show` poll used for watched units (non-service units without `NRestarts` are skipped). The first poll records a baseline, counter resets update it silently, and a `Unit Restarting` alert fires with the last 10 journal lines (`journalctl --unit=...`) once restarts within `units.restarts.window` reach `units.restarts.threshold`. Cooldown starts at `units.restarts.cooldown`, doubles up to 24 hours while restarts continue, and resets after a quiet window. Tracking stays in memory only.

The `reboot` alert knows a clean shutdown only from the daemon's own stop: systemd stops the daemon before a reboot or power-off, while a crash, kernel panic, or hypervisor reset leaves no stop behind. The title is `Reboot` after a clean stop and `Unexpected Reboot` without one. The first start records the boot ID without an alert. A report that cannot be delivered is retried after every daemon start; if the host boots again before it is delivered, only the latest boot is reported.

The `Reboot Required` alert checks both `/run/reboot-required` (with `/run/reboot-required.pkgs` when present) and whether `/boot` holds a same-flavor `vmlinuz-*` image newer than `/proc/sys/kernel/osrelease` using Debian version ordering, leaving `ProtectKernelModules=yes` intact. It waits `reboot.required.grace` before the first alert, reminds every `reboot.required.cooldown` (or once per boot when `0s`), alerts again if an even newer kernel is installed, retries failed deliveries with the same message ID, and persists the last reported boot and kernel in `state.json`.

The `storage` alert covers block I/O errors, ext4 errors, journal (JBD2) failures, and critical device-mapper errors such as an invalidated snapshot or a failing thin pool. A device managed by device-mapper is reported with the logical volume name it had when the error happened, so a snapshot that was removed or replaced later keeps its own. Routine kernel messages stay unnoticed: mounting or unmounting a read-only LVM snapshot, fsck advisories, and container storage warnings. The first error opens a `storage.burst` window, and everything that arrives until it closes is reported together under the title `Storage Error`. While errors keep coming, a device is summarised under the title `Storage Errors` once its `storage.cooldown` expires, and the cooldown doubles after every summary up to 24 hours. Once a device stays quiet for `storage.cooldown`, its episode ends with a closing summary.

After a restart, logins accepted during downtime are replayed from the saved journal cursor, condensed into a single summary if more than 20 occurred or downtime exceeded 10 minutes. OOM kills from the downtime are replayed the same way from the saved kernel journal cursor: the first in detail, the rest as one summary. Storage errors from the downtime are replayed into one report that quotes the downtime. The first start follows the live kernel journal and reports nothing from before it.

A configured mount that turns read-only is reported under the title `Read-Only Filesystem` with its filesystem type, device, and superblock options. The daemon reads the superblock options from `/proc/self/mountinfo`, so it is unaffected by the per-mount `ro` flag that the systemd sandbox sets. A filesystem that is already read-only when it is first seen, including after a daemon restart, is reported once as well; a filesystem whose read-only state was saved before a restart stays quiet. The mount is watched again only after it has turned writable, which is logged without a notification. An alert that cannot be delivered is retried from its check interval up to every 5 minutes. This covers `ext4` and `btrfs`: `xfs` shuts down on fatal errors instead of remounting read-only, which the kernel journal monitor reports.

The `ntp` monitor is disabled by default (`ntp.enabled: false`). It reads `NTPSynchronized` (and `NTP` only when unsynchronized) from `systemd-timedated` over `/run/dbus/system_bus_socket`, so it never invokes clock syscalls and stays compatible with `ProtectClock=yes`. Transient D-Bus or service errors are logged once and treated as unknown without alerting, keeping any open episode's timer intact. Recovery is logged without a notification, and an alert that no channel accepts is retried at the next check with the same message ID.

## Security

- Zero third-party Go dependencies; static binary (`CGO_ENABLED=0`) installed mode `0550` (`root:sys-monitor`), with `/etc/sys-monitor` and `/var/lib/sys-monitor` mode `0700` and `state.json` mode `0600`.
- Runs as the unprivileged `sys-monitor` user; journal access comes from the `systemd-journal` group. The unit drops all capabilities and sets `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateDevices`, `MemoryDenyWriteExecute`, `RestrictNamespaces`, `IPAddressDeny=link-local multicast`, `UMask=0077`, and a syscall allowlist of `@system-service` minus `@privileged` and `@resources`. The healthcheck unit additionally drops `systemd-journal` and sets `ProtectProc=invisible` and `ProcSubset=pid`.
- The daemon receives its config via `LoadCredential=` and never accesses `/etc/sys-monitor` directly. Every load reads through `os.Root` with `O_NOFOLLOW`, verifies `root:root` ownership, mode `0400` (`0440` via `LoadCredential=`), and `dev`/`ino` stability against TOCTOU, and caps the file at 64 KiB. Unknown JSON keys are rejected.
- Channel endpoints require HTTPS with TLS 1.3 and refuse redirects. Plain HTTP is allowed for loopback only, or anywhere with `allow_insecure_http`.
- Tokens are redacted from errors before they reach the log. Message bodies are HTML-escaped for Telegram and Matrix. Non-printable bytes in process names, kernel messages, and journal excerpts are escaped; excerpts are capped at 10 lines and 1.5 KB. Kernel messages quoted in `storage` alerts are escaped and cut to 240 bytes, and a device name is read from `/sys/block` only for `dm-<number>` devices.
- SSH logins are read only from journal records that root (`_UID=0`) wrote on behalf of the SSH service unit (`ssh.service` or `sshd.service`), so a session of any other user cannot forge an alert.
- The systemd watchdog is pinged only while the load, SSH, and kernel journal monitors are progressing; the kernel journal monitor is required while OOM or storage monitoring is on, so systemd restarts a stalled daemon.
- State (journal cursors, heartbeat, reported failures, reported read-only mounts, boot ID, pending reboot marker) is capped at 64 KiB, written atomically, and survives restarts.

## Install

APT repository, `amd64` and `arm64`:

```sh
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://webstudiobond.github.io/sys-monitor/webstudiobond.asc | sudo tee /etc/apt/keyrings/webstudiobond.asc > /dev/null
echo "deb [signed-by=/etc/apt/keyrings/webstudiobond.asc] https://webstudiobond.github.io/sys-monitor/deb stable main" | sudo tee /etc/apt/sources.list.d/sys-monitor.list
sudo apt update
sudo apt install sys-monitor
```

Or the `.deb` attached to a [release](https://github.com/webstudiobond/sys-monitor/releases): `sudo apt install ./sys-monitor_<version>_<arch>.deb`.

## Configuration

The package installs no config. Create `/etc/sys-monitor/config.json` for your host using [`examples/etc/sys-monitor/config.json`](examples/etc/sys-monitor/config.json) (installed at `/usr/share/doc/sys-monitor/examples/etc/sys-monitor/config.json`) as a reference. It must be owned by `root:root` with mode `0400`. Durations use Go's syntax (`25s`, `5m`, `6h`); unknown keys are rejected.

| Key | Default | Description |
| --- | --- | --- |
| `server_name` | required | Host label placed in every alert title (up to 128 characters). |
| `load.threshold` | required | 1-minute load average above which the host is considered overloaded. |
| `load.check_interval` | `25s` | How often the load average is sampled. `5s`–`1h`. |
| `load.cooldown` | `1m` | Minimum interval between load alerts. Doubles on consecutive alerts, up to 15 minutes. `0s`–`24h`. |
| `audit.repeat_window` | `0s` | Window during which duplicate alerts for the same user, source IP, and key are suppressed. `0s`–`24h`; `0s` disables suppression. |
| `audit.whitelist[]` | `[]` | Accepted logins that are never reported. Each rule requires at least one of `ip` (list of addresses or CIDRs) or `fingerprint` (list of `SHA256:…` digests), with an optional `user`. A login matches when the user, any listed IP, and any listed fingerprint match. Empty means every accepted login triggers an alert. |
| `disk.mounts[]` | `/` | Mounts reported in the load alert with used space and inodes (up to 8). Each entry takes `path`, an optional `threshold_pct` (1–99) for used space, and an optional `inode_threshold_pct` (1–99) for used inodes; either enables alerts. A mount that is read-only by design takes `"read_only": true` and is left out of the read-only remount alerts. On filesystems that report no inode count, `inode_threshold_pct` is ignored and `config validate` prints a warning. |
| `disk.check_interval` | `5m` | How often mount usage is measured. `1m`–`24h`. |
| `disk.cooldown` | `6h` | Re-alert interval while a mount stays above its threshold. Resets after usage drops at least 2 percentage points below the threshold. `0s`–`168h`. |
| `disk.escalation_step_pct` | `5` | Percentage-point increase since the last alert that triggers a re-alert before cooldown expires. |
| `disk.read_only.enabled` | `true` | Reports a configured mount whose filesystem turned read-only. |
| `disk.read_only.check_interval` | `30s` | How often the superblock of every configured mount is inspected. `10s`–`1h`. |
| `units.watch` | off | systemd units polled for the `failed` state. Up to 32 names; omit the `units` block to disable unit monitoring. |
| `units.check_interval` | `1m` | How often watched units are polled. `15s`–`1h`. |
| `units.restarts.enabled` | `true` | Reports watched services caught in a restart loop via `NRestarts`. |
| `units.restarts.threshold` | `3` | Minimum number of restarts within `units.restarts.window` that triggers an alert. `2`–`100`. |
| `units.restarts.window` | `15m` | Sliding window over which restarts are counted. `1m`–`24h`. |
| `units.restarts.cooldown` | `1h` | Minimum interval between repeat restart-loop alerts; doubles up to 24 hours while the loop persists. `5m`–`24h`. |
| `oom.enabled` | `true` | Reports processes killed by the kernel out-of-memory killer. |
| `oom.window` | `15m` | Period in which kills that follow a reported one are condensed into one summary. Doubles after each busy window, up to 1 hour. `1m`–`1h`; `0s` reports every kill on its own. |
| `reboot.enabled` | `true` | Reports every new boot of the host. |
| `reboot.required.enabled` | `true` | Reports when a reboot is required after updates (`/run/reboot-required` or a newer installed kernel in `/boot`). |
| `reboot.required.check_interval` | `15m` | How often pending reboot state is checked. `1m`–`24h`. |
| `reboot.required.grace` | `1h` | Delay before the first pending reboot alert while updates complete. `0s`–`24h`. |
| `reboot.required.cooldown` | `24h` | Reminder interval while a reboot remains pending. `1h`–`168h`; `0s` alerts once per boot. |
| `storage.enabled` | `true` | Reports storage and filesystem errors that the kernel logs. |
| `storage.burst` | `30s` | Period in which errors that follow the first one are collected into one report. `1s`–`5m`; `0s` reports the first error at once. |
| `storage.cooldown` | `1h` | Minimum interval between the summaries of one device and error class. Doubles after each summary, up to 24 hours. Also how long a device must stay quiet for its episode to end. `1m`–`24h`. |
| `ntp.enabled` | `false` | Reports when the system clock stays unsynchronized. Disabled by default; omit the `ntp` block to keep it off. |
| `ntp.check_interval` | `5m` | How often clock synchronization is queried over D-Bus. `1m`–`1h`. |
| `ntp.grace` | `10m` | How long the clock must stay unsynchronized before the first alert. `0s`–`24h`. |
| `ntp.cooldown` | `1h` | Minimum interval between repeat alerts while the clock stays unsynchronized. Doubles after each alert, up to 24 hours. `1m`–`24h`; `0s` sends one alert per episode. |

Each `user` may appear in one whitelist rule only: list every network and key of that account in that rule. Rules without `user` may repeat. Every list takes 1–16 values, and the whole whitelist takes up to 512 `ip` and `fingerprint` values. A `/0` prefix is rejected because it would whitelist every address. A rule that sets both lists accepts any of its keys from any of its networks.

Mounts outside systemd-masked paths (`/`, `/var`, `/srv`, `/mnt/...`) work out of the box as long as `sys-monitor` can traverse their parent directories. Mounts under paths hidden by `ProtectHome=yes` (`/home`, `/root`, `/run/user`) or `PrivateTmp=yes` (`/tmp`, `/var/tmp`) require a systemd drop-in; otherwise the daemon sees systemd's placeholder `tmpfs` in their place. It then leaves such a mount out of the load report and out of every alert, logs an error at start, and sends one `healthcheck` alert naming the mounts; `config validate` warns about every mount under such a path, since it runs outside the sandbox and cannot tell whether a drop-in exists. For `/home`, keeping `/root` and `/run/user` hidden:

```sh
sudo install -d -m 0700 /etc/systemd/system/sys-monitor.service.d
printf '[Service]\nProtectHome=read-only\nInaccessiblePaths=-/root -/run/user\n' | sudo tee /etc/systemd/system/sys-monitor.service.d/home.conf > /dev/null
sudo chmod 0400 /etc/systemd/system/sys-monitor.service.d/home.conf
sudo systemctl daemon-reload
sudo systemctl restart sys-monitor.service
```

Channels, keyed by name:

| Key | Applies to | Description |
| --- | --- | --- |
| `channels.<name>` | all | One named destination; routing rules refer to these names. |
| `channels.<name>.type` | all | `telegram`, `matrix`, or `ntfy`. |
| `channels.<name>.bot_token` | `telegram` | Telegram Bot API token. |
| `channels.<name>.chat_id` | `telegram` | Target Telegram chat ID. |
| `channels.<name>.url` | `matrix`, `ntfy` | Base URL of the homeserver or ntfy server. |
| `channels.<name>.room_id` | `matrix` | Target Matrix room ID (`!id` for room v12, or `!localpart:server`). |
| `channels.<name>.access_token` | `matrix` | Access token sent as `Authorization: Bearer`. |
| `channels.<name>.topic` | `ntfy` | Target ntfy topic (up to 64 characters). |
| `channels.<name>.token` | `ntfy` | Bearer token for servers that require authentication. Optional. |
| `channels.<name>.allow_insecure_http` | `matrix`, `ntfy` | Permits plain HTTP to non-loopback hosts. Optional, default `false`. |

Routing:

| Key | Description |
| --- | --- |
| `routing.<category>` | Delivery rule for one category: `audit`, `load`, `disk`, `units`, `oom`, `storage`, `reboot`, `ntp`, `healthcheck`, or `default`. |
| `routing.<category>.channels` | Primary destinations. Required, at least one. |
| `routing.<category>.fallback` | Destinations tried only when every primary channel fails. Optional. |
| `routing.<category>.escalate.after` | Number of alerts within `window` that triggers escalation. `2`–`100`. |
| `routing.<category>.escalate.window` | Period the alert count is measured over (up to `24h`). |
| `routing.<category>.escalate.channels` | Destinations added once escalation triggers. |

A category without a rule follows `default`; without a `routing` block every channel receives every alert. `healthcheck` and `reboot` do not support `escalate`. `fallback` and `escalate.channels` must not overlap with `channels` or with each other.

Partial delivery failures caused by transient errors are retried per channel with backoff from 5 seconds to 5 minutes for up to an hour; a message that a channel rejects outright is not retried. `audit`, `oom`, `storage`, and `reboot` alerts are retried until delivered; while the channels are down, `storage` keeps its first undelivered report and the latest 63.

Create and fill in the file:

```sh
sudo install -o root -g root -m 0600 /dev/null /etc/sys-monitor/config.json
sudo nano /etc/sys-monitor/config.json
sudo chmod 0400 /etc/sys-monitor/config.json
```

## Validation

```sh
sudo sys-monitor config validate
sudo sys-monitor test-notify
```

`config validate` checks the config, the configured mount points, and the watched units, and warns on stderr when an `inode_threshold_pct` is set on a filesystem that reports no inode count or when a mount lies under a path hidden by the systemd sandbox. When `ntp.enabled` is true, it also queries clock synchronization over D-Bus and warns on stderr if the query fails or the clock is not synchronized. `test-notify` sends a sample load report to every channel.

## Activation

```sh
sudo systemctl enable --now sys-monitor.service sys-monitor-health.timer
```

No units are enabled automatically on install.
