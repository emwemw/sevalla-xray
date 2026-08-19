# Sevalla deployment

This branch adds a web dashboard and runs Xray behind the dashboard's WebSocket reverse proxy.

## Build

Because the original `Dockerfile` is kept unchanged for backwards compatibility, configure Sevalla to use **Dockerfile.dashboard** as the Dockerfile path.

## Environment variables

- `PORT` — Sevalla's application port; normally Sevalla supplies this automatically.
- `ADMIN_PASSWORD` — strongly recommended. Protects `/api/*` and the dashboard with HTTP Basic Auth (`admin` / this password).
- `DATA_DIR=/data` — SQLite database directory.
- `WS_PATH=ray` — public WebSocket path used by subscription links.

## Persistent storage

Mount a Sevalla persistent volume at `/data`. Without persistent storage, the SQLite database and generated configs are lost on redeploy.

## Subscription

Each enabled config gets a URL like:

`https://YOUR-DOMAIN/sub/<token>`

The endpoint returns a VLESS WebSocket URI using the Sevalla HTTPS hostname and `/ray` path.

## Current MVP

- Dashboard
- UUID generation
- Named configs
- Enable/disable
- Delete
- Per-config traffic display from Xray Stats API
- Traffic limit display
- Subscription token generation
- WebSocket reverse proxy

Xray user statistics are collected by enabling `stats` and the level policies `statsUserUplink`, `statsUserDownlink`, and `statsUserOnline`, then querying `xray api statsquery`. See the Xray documentation for the traffic statistics and API configuration details.
