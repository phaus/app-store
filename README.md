# app-store

my personal [getumbrel](https://github.com/getumbrel) app-store, based on the [umbrel-community-app-store](https://github.com/getumbrel/umbrel-community-app-store).

## Apps

| App | Version | Category | Description |
|---|---|---|---|
| [OpenHands](phaus-openhands/) | 1.60.0 | AI | Autonomous AI coding agent (Agent Canvas) with a built-in `/config` web panel, reverse proxy behind Umbrel app proxy auth, scoped Docker socket proxy lifecycle control, and an Umbrel home screen metrics widget. See [openhands.dev](https://www.openhands.dev) / [GitHub](https://github.com/OpenHands/OpenHands). |
| [OpenPeeps](phaus-openpeeps/) | 2026-12-24-e1ea8b7d | Social | Federated social networking platform (ActivityPub) for running your own OpenPeeps community on Umbrel. Web UI + worker with Postgres/Redis storage. See [openpeeps.org](https://openpeeps.org) / [Codeberg](https://codeberg.org/openpeeps/openpeeps). |
| [QEMU guest agent](phaus-qemu-guest-agent/) | 11.1.1 | Development | QEMU guest agent for running Umbrel as a VM guest under QEMU. Exchange info with the host, plus a stats dashboard and Prometheus `/metrics` endpoint (port 16160). Based on [phaus/qemu-ga-container](https://github.com/phaus/qemu-ga-container). |
| [SSH Key Manager](phaus-ssh/) | 0.0.2-alpha | Development | Manage SSH public keys for the `root` and `umbrel` users via a web UI. Keys are validated, classified as post-quantum (PQ) or classical, written to both `authorized_keys` files and re-synced on every boot — no lockouts. See [phaus/umbrel-ssh](https://github.com/phaus/umbrel-ssh). |
