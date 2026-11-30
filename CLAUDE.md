# CLAUDE.md

Notes for Claude Code working in this repo. See README.md for what the app
does and how to run it.

## Project

Traveler's Reveille: a LAN device-discovery and Wake-on-LAN web app, run as
one Docker container with host networking. Go 1.24, standard library only,
except the SQLCipher driver vendored in `third_party/go-sqlcipher`.

- Repo: `TravelersReveille` · Docker image: `davidshawcodes/travelersreveille`
  (Docker Hub needs lower case) · binary and container: `reveille`
- Accounts differ: GitHub is `davidpshaw` (so the Go module path is
  `github.com/davidpshaw/TravelersReveille`), Docker Hub is `davidshawcodes`.
- License: GPL-3.0. New dependencies must be GPL-compatible.
- Owner works in Docker on a TrueNAS box with several 192.168.x subnets
  (one per Eero router).

## Commands

```sh
make test    # go test -race ./...
make lint    # go vet ./... + go run ./tools/doccheck
make build   # bin/reveille (needs a C compiler: CGO for SQLCipher)
make run     # runs with ./data as the data folder
make docker VERSION=0.1.0   # image davidshawcodes/travelersreveille:0.1.0
```

Run `make lint` and `make test` before every commit.

To publish: `make docker VERSION=x.y.z`, tag it `latest` too, then
`docker push` both tags (the owner runs `docker login` first). Images are
amd64 only so far; `make docker-multiarch` (adds arm64) has never been run.

## Local development (Windows + WSL)

The owner's PC runs Windows; build and run happen in WSL (Ubuntu 26.04, with
Go, make, Docker Engine and the Compose v2 plugin).

- From the Windows-side shell, run Linux commands as
  `MSYS_NO_PATHCONV=1 wsl -- bash -lc '...'` (without the variable, Git Bash
  mangles `/mnt/c/...` paths). The repo is `/mnt/c/Users/David/VSCode/TravelersReveille`.
- Compose is `docker compose` (with a space), not `docker-compose`.
- `docker-compose.override.yml` is local and git-ignored: it builds the
  `:dev` image from source, keeps data in `~/reveille-data` (not on `/mnt/c`,
  where SQLite locking is unreliable), and runs as uid/gid 1000. So
  `docker compose up -d --build` runs the current code.
- WSL uses mirrored networking (`networkingMode=mirrored` in
  `%UserProfile%\.wslconfig`), so the app sees the LAN (192.168.4.0/22).
  In WSL's default NAT mode it sees only a private 172.x network.

## Rules

- **Commits come from David Shaw.** Author and committer are David Shaw.
  Never add a `Co-Authored-By: Claude` line or any other Claude attribution
  to commit messages or PRs.
- **Every function has a doc comment.** Go functions and methods (exported
  or not, test helpers included) need a comment that starts with the
  function name, explains its purpose, and has `Parameters:` and `Returns:`
  sections (write "Parameters: none." / "Returns: nothing." when empty).
  Named JavaScript functions need JSDoc with `@param` for each parameter and
  `@returns`. The owner isn't a Go developer, so explain Go idioms in plain
  English. `tools/doccheck` enforces this and the Docker build runs it.
- **One database writer.** All changes go through `store.Write` (or a store
  method that uses it), which runs on the single writer goroutine. Never
  open another read-write connection. Reads use the read-only pool `s.r`.
  No network calls or other slow work inside a write function.
- **The SQLCipher key goes in the connection string** (`_pragma_key`), not
  a ConnectHook: the driver runs pragmas before hooks, and a hook-set key
  comes too late. See `openDB` in `internal/store/store.go`.
- **Schema changes are new numbered files** in `internal/store/migrations/`
  (`002_...sql`). Never edit an applied migration. The app backs up the
  database before migrating.
- **Data stays outside the container.** Don't create `/data` in the image
  or add a `VOLUME`. The app refuses to start without the bind mount, on
  purpose.
- **UI has no external dependencies.** Plain HTML/CSS/JS embedded in the
  binary: no frameworks, CDNs, web fonts or build step. Strict CSP: no inline
  scripts, inline styles or `style=` attributes, no `eval`. Insert user data
  as text (`lw.el`), never with `innerHTML`. Asset links carry `?v={{.Version}}`
  for cache busting. Avoid `confirm()`/`alert()`; use `lw.confirmButton`.
- **No agents on other subnets.** Multi-subnet coverage comes from host
  interfaces (`INTERFACES`). Remote-subnet unicast probing is a possible v2
  feature.

## Verified (as of 0.1.2, 2026-11-30)

- On the owner's TrueNAS (test instance http://192.168.7.200:38085, host
  networking, compose `secrets:`): the image runs, LAN scans find ~50
  devices, UI password login works over plain HTTP, and SQLCipher encryption
  of an existing database works (file on disk is encrypted, devices kept).
- Encrypting an existing database keeps nicknames, after both a clean stop
  and a hard kill that leaves a `-wal` file.
- In WSL with mirrored networking, scans find the LAN's devices too.

When testing anything browser-facing (login, forms, CSRF), use a LAN IP over
plain HTTP, not `localhost`: browsers treat localhost as a secure origin and
send headers (`Sec-Fetch-Site`) that a real NAS deployment never gets. That
difference hid the 0.1.1 login bug.

## Not yet verified

- The arm64 image has never been built.
- Wake-on-LAN against a real sleeping machine (from TrueNAS or WSL).
- mDNS and SSDP are tested against hand-built packets only, not real
  devices. ARP, the store, encryption, scheduling, wake, the API and the UI
  were exercised end to end.
- Behaviour next to TrueNAS's own avahi on port 5353 is untested. If the
  passive mDNS listener can't bind, the app logs a warning and active scans
  still work.

## Layout

```text
cmd/reveille/         start-up, privilege drop (PUID/PGID), healthcheck subcommand
internal/config/      environment variables
internal/netinfo/     interfaces, subnets, sweep lists
internal/discovery/   ARP, mDNS, SSDP, reverse DNS, merger, passive listeners
internal/store/       SQLite/SQLCipher, single writer, migrations, backups
internal/wol/         magic packets, wake verification
internal/icmp/        ping: raw socket, ping socket, TCP fallback
internal/schedule/    cron parser and scheduler
internal/events/      live-update hub (Server-Sent Events)
internal/web/         HTTP server, API, login, embedded templates and static files
tools/doccheck/       the doc-comment checker
third_party/          vendored go-sqlcipher (don't edit; see VENDORED.md)
```

## Ideas for later (from the design)

- v2: NetBIOS, LLMNR and WS-Discovery; merging two device rows by hand;
  remote-subnet probing (ping, TCP, reverse DNS, unicast NetBIOS/SSDP, no wake).
- v3, maybe: notifications (ntfy/Pushover) when a device goes offline or a
  wake fails.
