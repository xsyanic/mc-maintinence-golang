# mc-maintenance-golang

A tiny Minecraft **Java Edition** maintenance server written in Go (standard library only).
It shows a custom MOTD in the server list and kicks anyone who tries to join with a maintenance message.
Supports 1.7 through current versions, plus the legacy pre-1.7 ping.

## Usage

```bash
# run directly
go run .

# or build a binary
go build -o mc-maintenance .

./mc-maintenance -addr :25565 \
  -motd1 "§c§lDown for maintenance" \
  -motd2 "§7Back at 18:00 UTC" \
  -kick "§cMaintenance in progress.\n§7Check our Discord for updates." \
  -icon server-icon.png
```

Stop your real server first (or run this on its port once it's down), since two programs can't share `:25565`.
Stop with `Ctrl+C` / `SIGTERM`.

## Flags

| Flag | Default | Description |
|---|---|---|
| `-addr` | `:25565` | Address to listen on (`host:port`) |
| `-motd1` | `§c§lServer under maintenance` | First MOTD line |
| `-motd2` | `§7We'll be back soon!` | Second MOTD line |
| `-kick` | `§cThe server is currently under maintenance.\n§7Please try again later.` | Disconnect message shown on join |
| `-version` | `§cMaintenance` | Text shown in place of the version / ping in the server list |
| `-icon` | *(none)* | Path to a 64×64 PNG used as the server icon |
| `-max-conns` | `512` | Maximum concurrent connections |
| `-timeout` | `10s` | Per-connection I/O timeout |

Notes:
- Use `§` color/format codes (e.g. `§c` red, `§l` bold, `§7` gray). `\n` in flag values may need shell quoting such as `$'...\n...'` in bash if you want a real newline.
- The server list reports protocol `-1`, so clients show the `-version` text instead of a player count. To show a normal `0/0` instead, change `"protocol": -1` to `127` in `handleStatus`.
- Bedrock Edition is not supported.
