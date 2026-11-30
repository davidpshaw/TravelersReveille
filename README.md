# Traveler's Reveille

<sub>Repo: `TravelersReveille` · Image: `davidshawcodes/travelersreveille` · Binary: `reveille`</sub>

A small web app for your home network. It finds the devices on your LAN,
lets you give them nicknames, and wakes them with Wake-on-LAN, either with a
button or on a schedule.

![The Devices page: discovered devices with name, IP, MAC address, vendor, last seen and a Wake button](docs/screenshot-devices.png)
<sub>Screenshots use made-up demo devices.</sub>

- **Discovery:** ARP (every device, with its MAC address), mDNS/Bonjour
  (Apple devices, printers, Chromecasts, HomeKit, Linux with Avahi),
  SSDP/UPnP (TVs, Sonos, Plex/Jellyfin, routers) and reverse DNS. Scans run on
  a timer, and passive listeners pick up devices that announce themselves
  between scans.
- **Wake-on-LAN:** manual, by API, or on cron-style schedules, with an
  optional check that pings the device until it comes up.
- **One small container:** a single static Go binary (about 12 MB) with an
  embedded UI. The UI uses plain HTML, CSS and JavaScript, with no libraries,
  CDNs or web fonts, and runs under a strict Content-Security-Policy.
- **Your data stays outside the container:** one SQLite file in a folder you
  mount, optionally encrypted with SQLCipher.

## Quick start (Docker Compose)

```yaml
services:
  reveille:
    image: davidshawcodes/travelersreveille:0.1.3
    network_mode: host        # required: broadcast and multicast don't cross Docker's bridge
    cap_add: [NET_RAW]        # ICMP ping for wake checks
    environment:
      - TZ=America/New_York
      - PUID=568
      - PGID=568
    volumes:
      - /mnt/tank/apps/reveille:/data
    restart: unless-stopped
```

Create the host folder first (`mkdir -p /mnt/tank/apps/reveille`), then
`docker compose up -d` and open `http://<host>:8085`.

The app refuses to start if `/data` isn't mounted. That's deliberate: without
the mount, the database would live inside the container and the next upgrade
would delete it.

To require a login password or encrypt the database, see
[Password and encryption](#password-and-encryption). `docker-compose.yml`
is a fuller example listing every setting.

## Settings

| Variable | Default | What it does |
| --- | --- | --- |
| `DATA_DIR` | `/data` | Folder holding `reveille.db` and `backups/`. Must exist and be writable. |
| `HTTP_PORT` | `8085` | Port for the web UI and API. |
| `HTTP_ADDR` | (all) | Address to listen on, e.g. `192.168.4.10` to serve one interface only. |
| `INTERFACES` | (auto) | Comma-separated interfaces to scan, e.g. `eth0,eth1`. Auto picks every physical interface with an IPv4 address and skips Docker, VPN and loopback interfaces. |
| `PUID` / `PGID` | `568` | User and group the app runs as after start-up. It also owns the files in `/data`. |
| `TZ` | `UTC` | Time zone for log timestamps. Schedules have their own time zone. |
| `UI_PASSWORD` | (none) | Requires this password for the UI and API. Or use the `reveille_ui_password` secret instead; see [Password and encryption](#password-and-encryption). |
| `DB_KEY` | (none) | Encrypts the database with this key. Or use the `reveille_db_key` secret instead (recommended). |
| `DB_DECRYPT` | `false` | With the current key set, converts an encrypted database back to plain SQLite. |
| `UI_PASSWORD_FILE` / `DB_KEY_FILE` | (none) | Advanced: read the password or key from a file at some other path *inside the container*, instead of the secret. See [Other places for the files](#other-places-for-the-files). |
| `OUI_FILE` | `/app/oui.csv` | IEEE MAC vendor list. The Docker image includes it. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |

The scan interval, enabled protocols and default schedule time zone are set
on the Settings page and stored in the database.

## Password and encryption

Both are optional and off by default:

- **Login password:** the UI and API ask for a password.
- **Database encryption:** the database file is encrypted with SQLCipher
  (AES-256), so a copy of the file or its backups is unreadable without the
  key.

Each can be set in one of two ways. Use one way for each, not both: if the
app finds a value in both places it stops and the log says which two.

| | Login password | Encryption key |
| --- | --- | --- |
| **Simple:** in the compose file | `UI_PASSWORD=your-password` | `DB_KEY=your-key` |
| **Private:** a file on the NAS, as a Compose secret | secret `reveille_ui_password` | secret `reveille_db_key` |

The simple way puts the value where anyone who can read the compose file,
see the app's settings in TrueNAS, or run `docker inspect` can see it. That
may be fine for a login password on a home network. For the encryption key,
use the private way: a key sitting next to the database protects nothing.

### The private way, step by step

**1. Make the files on the NAS.** Run these on the NAS (on TrueNAS: System →
Shell, or SSH). They need root: if you're logged in as `admin`, run
`sudo -i` first. Use only the lines you need:

```sh
mkdir -p /mnt/tank/apps/reveille-secrets
cd /mnt/tank/apps/reveille-secrets

# Encryption key: 32 random bytes from OpenSSL, written as 44 characters.
openssl rand -base64 32 > db_key

# Login password: type it at the prompt (it isn't shown or kept in history).
printf 'Password: '; read -rs pw; printf '%s\n' "$pw" > ui_password; unset pw; echo

# Only root may read them.
chown root:root db_key ui_password
chmod 600 db_key ui_password
```

- OpenSSL is already installed on TrueNAS and most Linux systems. A random
  key is far stronger than anything typed by hand, but any long passphrase
  also works.
- Keep the files owned by root, not by `PUID` (568). The app starts as root
  and reads them before it switches to `PUID`, and on TrueNAS 568 is the
  shared "apps" user that other apps also run as. (Don't set `user:` in the
  compose file; the app needs to start as root.)
- One value per file. A trailing newline is ignored.

**2. Save a copy of the key off the NAS.** A password manager is ideal;
`cat /mnt/tank/apps/reveille-secrets/db_key` shows it. **If the key is lost,
the database can't be recovered.**

**3. Add the secrets to the compose file.** No environment variable is
needed: the app looks for these two names.

```yaml
services:
  reveille:
    # ...image, network_mode, environment, volumes as before...
    secrets:
      - reveille_ui_password     # turns on the login page
      - reveille_db_key          # turns on encryption

secrets:                         # at the left margin, not under services:
  reveille_ui_password:
    file: /mnt/tank/apps/reveille-secrets/ui_password
  reveille_db_key:
    file: /mnt/tank/apps/reveille-secrets/db_key
```

Change the `file:` paths to where your files are, but keep the names
`reveille_ui_password` and `reveille_db_key` exactly. How it works: Compose
makes each file appear inside the container at `/run/secrets/<name>`, and
the app looks there.

**4. Restart** (`docker compose up -d`, or save the app in TrueNAS). The log
shows where each value came from (never the value itself), and the result:

```text
msg="UI password is on" from=/run/secrets/reveille_ui_password
msg="database key found" from=/run/secrets/reveille_db_key
msg="encrypting the existing database"          (first start with a key only)
msg="web UI listening" addr=:8085 login=true encrypted=true
```

**5. Delete the unencrypted backup.** When it first encrypts an existing
database, the app saves a copy of the old, plain file as
`backups/reveille-pre-encrypt-<date>-<time>.db`. Once you're happy, delete
it. Backups made after that are encrypted with the same key.

### Checking and undoing encryption

- To check the file on disk, `head -c 16 reveille.db; echo` in the data
  folder prints `SQLite format 3` for a plain database and random bytes for
  an encrypted one. SQLCipher encrypts the write-ahead log too.
- With a wrong key, or an encrypted database and no key, the app stops with
  a clear error instead of starting with an empty database.
- To turn encryption off, start once with the key still set and
  `DB_DECRYPT=true`, then remove both.

### If something's wrong

The app stops at start-up, with the reason in the log, rather than run with
a setting you didn't mean:

- **"set twice"**: the password or key is in two places, such as
  `UI_PASSWORD` and the secret. Remove one.
- **"bind source path does not exist"** (from Docker, before the app
  starts): a `file:` path under `secrets:` is wrong. Fix the path.
- **"it is a folder, not a file"**: the same mistake with a `volumes:` mount
  instead of `secrets:`; Docker mounts an empty folder in place of the
  missing file.
- **"is empty"**: the file has nothing in it, which would otherwise turn the
  password or encryption off without a word.

### Other places for the files

For setups other than Compose secrets (Kubernetes, or a file mounted
somewhere else), `UI_PASSWORD_FILE` and `DB_KEY_FILE` name a file to read
instead. The path is **inside the container**, never a path on the NAS: the
container can't see the NAS's files unless they're mounted in. Most people
never need these.

## Upgrading

1. Change the image tag in your compose file (or `docker compose pull` for `latest`).
2. Run `docker compose up -d`. The `/data` folder on the host is untouched.
3. If the new version changes the database schema, the app first copies the
   database to `/data/backups/` and then migrates it. It keeps the last 5 backups.

To roll back, stop the container, copy the backup over `/data/reveille.db`,
and start the previous image tag.

## Multiple subnets

The app covers every subnet the host has a network interface on, with full
discovery and Wake-on-LAN on each. Broadcast and multicast don't cross
routers, so a subnet the host only reaches through a router can't be scanned
or woken. To cover another subnet, connect the host to it (a second NIC or a
USB Ethernet adapter on that router's LAN), then list both interfaces in
`INTERFACES`.

## Wake-on-LAN tips

- Wake-on-LAN must be enabled in the target's BIOS/UEFI and in its network
  adapter's settings. Most machines only wake from a wired connection.
- The packet goes to the subnet's broadcast address on UDP port 9. Both can be
  changed per device, and a SecureOn password can be set for adapters that use one.
- "Check it wakes" pings the device every 5 seconds for up to 3 minutes and
  marks it online when it answers.

![A device's page: nickname and notes, Wake-on-LAN settings and its schedules](docs/screenshot-device.png)

## Schedules

Schedules use standard 5-field cron syntax: `minute hour day month weekday`.

| Expression | Means |
| --- | --- |
| `30 6 * * 1-5` | 6:30 on weekdays |
| `0 7 * * sat,sun` | 7:00 on weekends |
| `*/30 8-18 * * *` | every 30 minutes from 8:00 to 18:30 |
| `@daily` | midnight every day |

Each schedule has its own time zone. If the container was down when a run
was due, that run is skipped, not run late. The UI shows the next few run
times as you type an expression.

![The Schedules page: each schedule's device, cron expression, time zone, next and last run](docs/screenshot-schedules.png)

## API

Every UI action has a JSON API. If a UI password is set, send it as
`Authorization: Bearer <password>`.

| Method | Path | Does |
| --- | --- | --- |
| GET | `/api/devices?online=&q=&subnet=` | List devices |
| GET / PATCH / DELETE | `/api/devices/{id}` | Read, edit (`nickname`, `notes`, `wol_port`, `wol_broadcast`, `secureon`) or forget a device |
| POST | `/api/devices/{id}/wake?verify=true` | Wake a device |
| POST | `/api/wake` | Wake by MAC: `{"mac": "aa:bb:cc:dd:ee:ff"}` |
| GET | `/api/devices/{id}/wakes`, `/api/wakes` | Wake history |
| GET / POST | `/api/schedules` | List or create (`device_id`, `cron`, `timezone`, `enabled`, `verify`) |
| PATCH / DELETE | `/api/schedules/{id}` | Edit or remove a schedule |
| GET | `/api/cron/preview?expr=&tz=` | Next 5 run times for an expression |
| GET / POST | `/api/scan` | Scan status, or start a scan |
| GET / PATCH | `/api/settings` | Scan interval, protocols, default time zone |
| GET | `/api/subnets`, `/api/info` | Subnets with device counts; version and status |
| GET | `/api/events` | Live updates (Server-Sent Events) |
| GET | `/api/health` | Health check (no login needed) |

Home Assistant example:

```yaml
rest_command:
  wake_office_pc:
    url: http://192.168.4.10:8085/api/devices/12/wake
    method: POST
    headers:
      Authorization: !secret reveille_bearer   # "Bearer <password>"
```

## Development

Everything is Go's standard library apart from one dependency: the SQLCipher
driver, which is vendored in `third_party/go-sqlcipher`
([WissCore/go-sqlcipher](https://github.com/WissCore/go-sqlcipher), SQLCipher
4.15.0). Builds need a C compiler but no network access.

```sh
make build   # bin/reveille
make test    # unit tests with the race detector
make lint    # go vet + the doc-comment check
make run     # build and run with ./data as the data folder
make docker VERSION=0.1.0
```

**Comment rule.** Every Go function and method has a comment that starts
with its name and has `Parameters:` and `Returns:` sections. Every named
JavaScript function has a JSDoc comment with `@param` and `@returns`.
`go run ./tools/doccheck` enforces this, and the Docker build runs it.

### Layout

```text
cmd/reveille/          start-up, privilege drop, wiring, healthcheck subcommand
internal/config/      environment variables
internal/netinfo/     interfaces and subnets
internal/discovery/   ARP, mDNS, SSDP, reverse DNS, merger, passive listeners
internal/store/       SQLite/SQLCipher: single writer, migrations, backups
internal/wol/         magic packets and wake verification
internal/icmp/        ping (raw socket, ping socket, or TCP fallback)
internal/schedule/    cron parser and scheduler
internal/events/      live-update hub
internal/web/         HTTP server, API, login, embedded UI
tools/doccheck/       the doc-comment checker
third_party/          vendored SQLCipher driver
```

### How writes work

SQLite allows one writer at a time. The app keeps exactly one read-write
connection, owned by a writer goroutine. Every change is queued to it through
`store.Write`, and it batches queued changes into one transaction, with a
savepoint per change so one failure doesn't undo the others. Reads use a
separate pool of read-only connections, which WAL mode lets run alongside the
writer. Network work never happens inside a transaction.

## License

Traveler's Reveille is free software, released under the
[GNU General Public License v3.0](LICENSE). The vendored SQLCipher driver in
`third_party/go-sqlcipher` keeps its own licenses (MIT, BSD-style and public domain, all
compatible with the GPL); see `third_party/go-sqlcipher/LICENSE` and `NOTICE`.
