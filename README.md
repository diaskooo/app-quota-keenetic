# AppQuota

[Русская версия](README.ru.md)

Daily app limits for home network devices on Keenetic and Netcraze routers:
"YouTube — 2 hours a day", "games — an hour on weekdays and three on weekends, from 15:00 to 21:00", "3 GB of internet a day, slow after that".

*Daily per-app screen-time and traffic quotas for Keenetic / Netcraze routers (KeeneticOS; installs from the router's web panel or via Entware); web UI in Russian and English, detailed docs in Russian.*

> **Status.** An unofficial project, not affiliated with Keenetic or Netcraze. Tested on Keenetic Hero 4G (KN-2310),
> KeeneticOS 5.02 (beta), Entware in the internal storage. The aarch64 build (Netcraze Hopper NC-3811 and others) passes
> the same tests but has not been tested on a router yet. Questions and bugs go to [Issues](https://github.com/diaskooo/app-quota-keenetic/issues):
> the vendor's technical support does not advise on third-party packages.

## Features

KeeneticOS can block applications on a schedule, but has no "N minutes a day" limit. appquota adds it:

- **Time limit** for an application or a category (video, games, social networks) — separately for weekdays and weekends.
- **Daily traffic limit** — for example, "2 GB for game downloads".
- **Allowed hours** — for example, games only from 15:00 to 21:00.
- **Restriction by hours** — for example, from 23:00 to 07:00 the internet of the group's devices is no faster than 1 Mbit/s.
- **Block or slow down.** When the limit is used up, the application is blocked. Instead of blocking, you can slow down
  the device's internet — including by a limit on the device's total traffic.
- **Scheduled priorities** — during working hours video gets a low IntelliQoS priority across the whole network.
- **Always blocked** — for example, torrents or TikTok are never allowed; open them for 30 minutes or an hour when needed.
- **Manual control for today:** +15/30/60 minutes, +500 MB/1 GB, allow for 30 min / 1 h, block or allow until the end of the day, pause.
- **History and traffic:** minutes and traffic per day for up to 90 days, traffic by device, application and category.
- **Log:** when rules and priority schedules triggered over the last 7 days, why, and when they were lifted.
- **Web interface** in the style of the Keenetic panel, installs on a phone as an app; sign-in with a Keenetic user's password.
- **Monitor mode:** at first it only counts and shows what it would do, and only later starts blocking.

**How it works.** Every 5 minutes appquota reads the per-minute statistics of the router's traffic classification service (NTCE).
A minute counts if the application transferred more than a threshold during it (512 KB by default): background requests
do not use up the limit. To block, appquota adds an "Application filter" profile `aq_<mac>` to the device. Your own
profiles, speed limits and priorities are left untouched or restored to their original state.

## What it looks like

**[Try the demo](https://diaskooo.github.io/app-quota-keenetic/)** — the interface in a browser on made-up data,
without a router: you can add time, block, edit rules and groups (until the page is reloaded).

![The "Today" screen on a computer: rule cards with time and traffic used, remaining limit, and buttons for +15 min, blocking and allowing until the end of the day](docs/img/today-desktop.png)

<p>
  <img src="docs/img/today.png" width="32%" alt="The &quot;Today&quot; screen on a phone: remaining limit by rule and device">
  <img src="docs/img/rules.png" width="32%" alt="The &quot;Rules&quot; screen on a phone: a table of rules with time and traffic limits, slow-down after the limit, and toggles">
  <img src="docs/img/traffic.png" width="32%" alt="The &quot;Traffic&quot; screen on a phone: toggles, filters and a chart of traffic by application over 3 hours">
</p>

<details><summary>Other screens</summary>

<p>
  <img src="docs/img/history.png" width="32%" alt="The &quot;History&quot; screen on a phone: minutes per day over 30 days, the limit line and the daily average">
  <img src="docs/img/groups.png" width="32%" alt="The &quot;Groups&quot; screen on a phone: devices in groups and a random MAC warning">
  <img src="docs/img/settings.png" width="32%" alt="The &quot;Settings&quot; screen on a phone: pause, polling interval, active minute threshold, access from the home network">
</p>

![The "Today" screen in the light theme on a computer](docs/img/today-light.png)

</details>

The theme follows the device setting. The data in the screenshots is made up: this is the `go run ./tools/demo` demo.

## Requirements

- A Keenetic or Netcraze router with KeeneticOS 5.x and the "Application filter". The build is chosen by the Entware
  architecture that the vendor's help names for your model:

  | Build | Entware | `uname -m` | Models (examples) | Tested |
  |---|---|---|---|---|
  | `mipsel` | `mipselsf-k3.4` | `mips` | Keenetic Hero 4G (KN-2310) and others on MT7621 | yes |
  | `aarch64` | `aarch64-k3.10` | `aarch64` | Netcraze Hopper (NC-3811), Keenetic Hopper (KN-3811) | no |

  There is no build for MIPS big-endian (Entware `mipssf-k3.4`).
- The "Open Package support" (OPKG) component and space for `/opt`: a USB drive with ext4 or the internal storage.
  Entware is needed only for installing via SSH.
- The traffic classification service (NTCE) and collection of its statistics. On models with less than 256 MB of RAM
  collection is off by default — appquota will offer to turn it on with a button.
- The router clock is synchronized via NTP: days and allowed hours are counted by the router's time.
- ~10 MB of free RAM with NTCE running. ~9 MB in `/opt`, ~30 MB during installation or update.
- For slowing down — the "Traffic shaper" component; for priorities — "Application prioritization" enabled
  in IntelliQoS.

## Installation

Two ways, the program is the same:

| | Via the router's web panel | Via SSH (Entware) |
|---|---|---|
| What you need | just a browser | Entware and an SSH client |
| What gets installed | the `appquota-<arch>-opt.tar.gz` archive directly into `/opt` | the `appquota-<arch>.tar.gz` archive or the `.ipk` package |
| Entware and SSH on port 222 | not installed | already there |
| If Entware is already in `/opt` | not suitable — use SSH | ✓ |
| Tested on a router | partially (see below) | yes |

After installation the service starts when the router boots, restarts after a crash, and starts in **monitor
mode**: it counts time and shows what it would block, but does not change the router.

### Via the web panel

> This method is new: the web CLI commands, KeenDNS publishing and enabling NTCE have been tested on a router, but
> installation from the archive as a whole has not yet. If something goes wrong, write to [Issues](https://github.com/diaskooo/app-quota-keenetic/issues)
> and install via SSH.

1. **Components.** "Management" → "General settings" → "Component options": "Open Package
   support", and for a USB drive also "Ext file system". The router will reboot.
2. **Storage.** A USB drive with ext4 that stays connected — or the internal storage (help: Keenetic Hero 4G
   [20980](https://support.keenetic.ru/hero-4g/kn-2310/ru/20980.html) and
   [18482](https://support.keenetic.ru/hero-4g/kn-2310/ru/18482.html)).
3. **Installation.** Open the web panel command line `http://192.168.1.1/a`, the "Parse" tab, and run the
   commands one at a time (for Hopper — `aarch64` instead of `mipsel`):
   ```
   opkg disk storage:/ https://github.com/diaskooo/app-quota-keenetic/releases/latest/download/appquota-mipsel-opt.tar.gz
   system configuration save
   ```
   `storage:` is the internal storage. For USB — the name of the drive's partition, which the `ls` command shows in the same place.
   If the answer is `disk is unchanged`, a drive for OPKG has already been selected: it most likely has Entware on it — in that case
   install via SSH.
4. Open `http://192.168.1.1:8091` — the rest is [all in the web interface](#first-run).

### Via SSH

1. **Entware** — following the help for your model: the "Open Package support" component, then the Entware installer
   (`mipsel-installer.tar.gz` for Hero 4G, `aarch64-installer.tar.gz` for Hopper):

   | Where | Help | Keep in mind |
   |---|---|---|
   | USB drive (ext4, plus the "Ext file system" component) | Keenetic Hero 4G: [20980](https://support.keenetic.ru/hero-4g/kn-2310/ru/20980.html), Netcraze Hopper: [20980](https://support.netcraze.ru/hopper/nc-3811/ru/20980.html) | the drive must stay connected |
   | Internal storage | Keenetic Hero 4G: [18482](https://support.keenetic.ru/hero-4g/kn-2310/ru/18482.html), Netcraze Hopper: [18482](https://support.netcraze.ru/hopper/nc-3811/ru/18482.html) | the installer calls this option little-tested; appquota writes to flash memory at most once every 10 minutes and keeps its log in RAM |

   Log in to the Entware shell (SSH on port **222**, user `root`) and change the default password: `passwd`.
   On a router with 128 MB of RAM, installing Entware may turn off NTCE due to lack of memory — appquota will show this
   and offer to turn the service back on.
2. **appquota** — as an archive or a package, the files are the same:

   | | `.tar.gz` archive | `.ipk` package |
   |---|---|---|
   | Installation | `sh install.sh` | `opkg install` |
   | Shown in `opkg list-installed` | no | yes |
   | Wrong architecture | `install.sh` stops before installing and tells you which archive you need | `opkg` refuses to install the package |
   | Removal | in the interface or `uninstall.sh` — together with the settings | `opkg remove appquota` — the settings remain |

   Files are downloaded to `/opt/tmp`: `/tmp` on the router is in RAM.

   **Archive:**
   ```sh
   opkg update && opkg install curl
   mkdir -p /opt/tmp && cd /opt/tmp
   case "$(uname -m)" in aarch64) A=aarch64 ;; *) A=mipsel ;; esac
   curl -fLO https://github.com/diaskooo/app-quota-keenetic/releases/latest/download/appquota-$A.tar.gz
   tar -xzf appquota-$A.tar.gz && sh appquota/install.sh
   rm -rf appquota appquota-$A.tar.gz
   ```

   **opkg package:**
   ```sh
   opkg update && opkg install curl
   mkdir -p /opt/tmp && cd /opt/tmp
   case "$(uname -m)" in aarch64) A=aarch64 ;; *) A=mipsel ;; esac
   curl -fLO https://github.com/diaskooo/app-quota-keenetic/releases/latest/download/appquota-$A.ipk
   opkg install ./appquota-$A.ipk && rm appquota-$A.ipk
   ```
   The package can be installed over an installation from the archive.

<details><summary>Router without access to GitHub: download on a computer</summary>

Download `appquota-mipsel.*` or `appquota-aarch64.*` from the
[Releases](https://github.com/diaskooo/app-quota-keenetic/releases/latest) page and copy it to the router
(Entware has no SFTP, so the `-O` flag is needed):
```sh
ssh -p 222 root@192.168.1.1 mkdir -p /opt/tmp
scp -O -P 222 appquota-mipsel.ipk root@192.168.1.1:/opt/tmp/
```
Then — the commands above without `curl`: `cd /opt/tmp` and `tar -xzf …` or `opkg install ./appquota-mipsel.ipk`.
</details>

### First run

1. Open **`http://192.168.1.1:8091`** (your router's address, port 8091). Sign in with the name and password of a Keenetic
   user with access to the router's web interface, for example `admin`. The password is checked by the router itself; appquota
   does not store it. The browser remembers the sign-in for 30 days. The sign-in form has a language selector: Russian or English.
2. If traffic classification (NTCE) or collection of its statistics is off, "Settings" will have the
   **"Enable classification"** button. In a few minutes the devices' applications will appear in "Traffic".
3. **"Groups"** — create a group and add devices from the router's list to it.
4. **"Rules"** — choose categories and (or) applications from the NTCE catalog, set time and traffic limits for
   weekdays and weekends, allowed hours and the action: block or slow down.
5. Watch "Today" and "History" for a few days. The commands that would have been run are shown in "Settings" →
   "Diagnostics".
6. Turn on blocking: "Settings" → "Mode" → **"Blocking"**.

**Access from the internet and installing on a phone.** "Settings" → "Access from the internet" → "Publish": the page
will open at `https://appquota.<KeenDNS-name>.keenetic.name` — from home and from the internet, over HTTPS. You need a KeenDNS
name (the router's "Domain name" page). On Android, open this address in Chrome → ⋮ menu → "Install app":
installation works only over HTTPS, that is, via KeenDNS.

Access by the router's IP can be turned off or moved to another port: "Settings" → "Access from the home network".
All configuration fields, slowing down and scheduled priorities are described in [docs/config.md](docs/config.md).

## Updating and removal

**Updating.** "Settings" → "Update" → "Check for updates" → "Install". appquota downloads the archive
for its architecture from GitHub, verifies SHA-256 against the release's `SHA256SUMS` file, checks that the new program
starts, replaces itself and restarts; you will need to sign in again. Via SSH, update with the same commands as for
installation. The config, the day's accounting, history and mode are preserved. What has changed — in [CHANGELOG.md](CHANGELOG.md).

**Removal.** First the `aq_*` profiles are removed, your speed limits and priorities are restored, and the KeenDNS
publication is deleted. Your own filter profiles are not changed.

| Installed | How to remove | Settings in `/opt/etc/appquota` |
|---|---|---|
| via the web panel | "Settings" → "Removal"; the storage is released in the web CLI: `no opkg disk`, `system configuration save` | deleted |
| as an archive via SSH | "Settings" → "Removal" or `sh /opt/share/appquota/uninstall.sh` | deleted |
| as a package | `opkg remove appquota` | kept for reinstallation |

If the router did not allow removing the profiles, the files are not deleted — fix the error and try again. To temporarily lift all
restrictions without removing appquota, use the pause in "Settings".

## Limitations

- **Accuracy is about a minute per session.** Paused time is not counted; background loading may add a minute.
- **Video does not stop immediately.** Blocking drops packets, and the player plays out its buffer — up to a minute.
- **The traffic limit can be exceeded** by the amount downloaded between polls. Near the limit appquota polls the router once
  a minute, but for a 100 Mbit/s download the overrun is up to 1–1.5 GB.
- **Slowing down applies to all of the device's internet**, not just the rule's applications: KeeneticOS cannot
  limit the speed of a single application. It works only over IPv4 and does not work in access point and repeater modes.
- **Devices are identified by MAC.** A phone with a random (private) MAC may change its address, and the limit will stop
  applying. The interface warns about such devices — turn off "Private Wi-Fi Address" on them for the home network.
- **VPNs and proxies** are not recognized by NTCE: such applications are neither counted nor blocked.
- **NTCE may turn off** when memory runs low. appquota shows a warning and, if this is enabled
  in "Settings", turns the service back on itself — at most once an hour.
- **A sudden power loss** may cost the last minutes of accounting: they are written to flash memory every 10 minutes.
- **Access to the router is by token.** appquota controls the router via RCI on `127.0.0.1:79`. KeeneticOS 5.2 marks
  passwordless access as deprecated and will soon remove it, so appquota issues itself an access token (label
  `appquota` in the router's web panel: "Users and access" → "Access tokens") and deletes it when the program is removed.
  The status is in "Settings" → "Router access". If it says "no access", and "Diagnostics" shows the "Polling error"
  `rci: HTTP 401` or `403`: click "Issue token"; if that does not help, create a token for the admin user in the router's web panel
  and paste it into "Set token manually". Without signing in to the interface, the token can be written to the file
  `/opt/etc/appquota/rci-token` (permissions 0600), then restart the service.

## Security

- **Whoever can sign in can lift the limits.** Any Keenetic user with access to the router's web interface
  (the `http` tag) can sign in — give such accounts only to adults. Accounts only for VPN, SMB, etc.
  cannot sign in.
- Passwords are checked by the router; appquota stores only random session tokens in memory. Password guessing is limited:
  after several failures, sign-in is suspended for 5 minutes.
- The service listens on `127.0.0.1` and the router's private address in the home network — never WAN. By the router's IP the connection is
  unencrypted, and the password travels over the home network in plain text; via KeenDNS — over HTTPS.
- On the router appquota changes only its own `aq_*` filter profiles and their assignments, device speed limits in
  "slow down" rules, IntelliQoS priorities from the schedule and, if allowed, turns on the NTCE service. Original values
  are saved and restored. With buttons in "Settings" — it turns on NTCE and creates or deletes the `appquota` KeenDNS proxy.
- Updating from the interface downloads only this repository's releases over HTTPS and verifies SHA-256 against the
  `SHA256SUMS` file of the same release: this protects against a corrupted download, but not against the release itself being replaced.
- Installing via the web panel does not install Entware and does not open SSH on port 222.
- The RCI access token grants router administrator rights. appquota stores it in `/opt/etc/appquota/rci-token`
  (permissions 0600, root only) and never shows it in the interface, the API or the log. The token is issued with the label
  `appquota`; when the program is removed, appquota deletes it on the router.

Details: brute-force protection, CSRF and DNS rebinding — in [docs/api.md](docs/api.md).

## Documentation

- [docs/config.md](docs/config.md) — all configuration fields, slowing down, priorities, files on the router.
- [docs/api.md](docs/api.md) — HTTP API for your own scripts and monitoring.
- [CHANGELOG.md](CHANGELOG.md) — changes by version and migration from earlier versions.
- [CONTEXT.md](CONTEXT.md), [docs/platform-findings.md](docs/platform-findings.md) — how NTCE and RCI work
  and what has been tested on the router.

## Development

Go with no external dependencies except `golang.org/x/crypto/argon2`. The web interface is vanilla JS without a build step. Project
rules and code structure — in [AGENTS.md](AGENTS.md).

```powershell
go run ./tools/demo                            # interface on synthetic data: http://127.0.0.1:8090, password demo
go run ./tools/demo -export _site              # the same as static files for GitHub Pages (.github/workflows/pages.yml)
pwsh ./build.ps1 vet                           # gofmt + go vet
pwsh ./build.ps1 test                          # tests
pwsh ./build.ps1 package                       # dist/: archives, /opt archives, .ipk, SHA256SUMS
pwsh ./build.ps1 deploy -Router 192.168.1.1    # build and replace the program on the router (SSH, port 222)
```
Release: a `v*` tag → GitHub Actions builds the archives, packages and `SHA256SUMS` and publishes them in Releases.

## License

[MIT](LICENSE). The program is provided "as is"; you use it at your own risk.
