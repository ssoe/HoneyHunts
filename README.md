# HoneyHunts

Standalone, single-binary Go service (`huntme-discord`) for Final Fantasy XIV S-Rank & SS-Rank hunt notifications, S-Rank spawn mapping, FATE tracking, and Discord commands.

Replaces the legacy multi-script Python setup with one lightweight, `CGO_ENABLED=0` Go binary backed by embedded SQLite (WAL mode), exact Lumina map transforms, and a single resilient Sonar WebSocket stream.

## Features

- **S-Rank & SS-Rank Notifications**: Real-time Discord webhook alerts across supported Data Centers with configurable role pings, live HP and player-count embed updates, and automatic death updates (including SS-minion and SS-boss tracking).
- **S-Rank Spawn Mapping**: Tracks spawn eliminations per world, zone, and instance, automatically resetting cycles on S-Rank death and adjusting respawn windows for FFXIV maintenance.
- **Visual Zone Maps (`!map` & `/map`)**: Generates clean zone maps displaying possible S-rank spawn locations.
- **FATE Notifications & History**: Alerts on S-Rank trigger FATEs (when the linked S-Rank window is open) and World Boss FATEs, while tracking recent FATE history and completion streaks.
- **Prefix & Slash Commands**: Supports both `!` prefix commands and Discord `/` slash commands with autocomplete, plus admin commands for map resets and maintenance overrides.

## Discord Commands

| Prefix Command                                                                                                                         | Slash Command | Description                                                                                                                                             |
| :------------------------------------------------------------------------------------------------------------------------------------- | :------------ | :------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `!map <mob or zone> <world> [instance]`                                                                                                | `/map`        | Renders S-Rank mapping, remaining spots, respawn window, and spawn condition (e.g. `!map garlok twin`, `!map pale rider odin`, `!map sansheya shiva 2`) |
| `!senmurv <world>`<br>`!orghana <world>`<br>`!sansheya <world> [instance]`<br>`!minhocao <world>`<br>`!fate <name> <world> [instance]` | `/fate`       | Shows the last 5 recorded FATE statuses, consecutive `Completed` streak, and linked S-Rank respawn window                                               |
| `!fixmap <mob or zone> <world> [instance] [before_epoch]`                                                                              | `/fixmap`     | _(Admin)_ Deletes mapping points for a zone/world/instance (optionally only older than `before_epoch`)                                                  |
| `!maintmode [epoch] [scope]`                                                                                                           | `/maintmode`  | _(Admin)_ Records an FFXIV maintenance end timestamp (`ALL`, `EU`, `OCE`, `Light`, `Chaos`, `Materia`, or World name)                                   |

## Quick Start

### Prerequisites

- Go 1.24+ (for building from source; no runtime dependencies or CGO required on the target server).
- An authorized Sonar WebSocket URL (`SONAR_WSS_URL`).
- A Discord Bot Token (`DISCORD_TOKEN`, with **Message Content Intent** enabled if using `!` prefix commands) and Discord Webhook URLs.

### Configure & Run Locally

1. Copy `.env.example` to `.env` and fill in your `SONAR_WSS_URL`, `DISCORD_TOKEN`, webhook URLs, and role IDs:
   ```bash
   cp .env.example .env
   ```
2. Run directly:
   ```bash
   go run ./cmd/huntme-discord -env .env
   ```
3. _(Optional)_ Carry over recent S-Rank death timers and mapping from a legacy HoneyHunts SQLite `hunts.db` on first boot:
   ```bash
   go run ./cmd/huntme-discord -env .env -import-legacy-db /path/to/hunts.db
   ```

### Safe Debug-Only Testing (`DEBUG_URL`)

To test without touching any production Discord channels or pinging roles, run with `-debug-only` (or set `DEBUG_ONLY_MODE="true"` in `.env`):

```bash
# Redirects ALL webhooks exclusively to DEBUG_URL, suppresses actual role pings via allowed_mentions,
# and isolates SQLite writes to ./huntme-discord-test.db:
./huntme-discord -env .env -debug-only -no-bot
```

On Windows PowerShell you can also use `.\run-test.ps1 -NoBot` (or `.\run-test.ps1` to test commands too).

## Debian / Linux VPS Deployment

1. Build a self-contained static Linux `amd64` release tarball on Windows (runs `go test ./...`, cross-compiles `CGO_ENABLED=0`, and normalizes scripts to LF):
   ```powershell
   .\deploy\build-linux.ps1
   ```
   Outputs `dist\huntme-discord-linux-amd64.tar.gz` and `dist\update-from-tarball.sh`.
2. Upload to your VPS:
   ```powershell
   scp .\dist\huntme-discord-linux-amd64.tar.gz .\dist\update-from-tarball.sh user@your-vps:/tmp/
   ```
3. Install or upgrade in one step on the VPS (preserves existing `/opt/huntme-discord/.env` and SQLite databases on upgrades):
   ```bash
   cd /tmp
   chmod +x update-from-tarball.sh
   sudo ./update-from-tarball.sh
   ```
4. On a fresh install, populate `/opt/huntme-discord/.env` and start the service:
   ```bash
   sudo nano /opt/huntme-discord/.env
   sudo systemctl start huntme-discord
   sudo journalctl -u huntme-discord -f
   ```

## Attribution & Disclaimer

- Spawn point data originates from [img02/HuntHelper](https://github.com/img02/HuntHelper) (MIT License).
- World, zone, map transform, aetheryte, and mob metadata were extracted via Lumina.
- Live hunt and FATE streams integrate with FFXIV Sonar, Faloop, and is.xivup.com.
- FINAL FANTASY is a registered trademark of Square Enix Holdings Co., Ltd. © SQUARE ENIX. This is an unofficial fan project.
