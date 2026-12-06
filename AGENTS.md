# RenderRanch: notes for coding agents

Easy render farm for Blender. One Go executable (Windows `RenderRanch.exe`, Linux `renderranch`) that is either the **server** (has the `.blend`) or a **worker**. It wraps Flamenco 3.9.3 (downloaded at run time) and removes Flamenco's need for shared storage by moving files over HTTP.

## Layout

| File | What |
|---|---|
| `main.go` | flags, startup; `rr-task` (copy of the exe) runs `runTask` |
| `app.go` | role switching, settings, shutdown cleanup |
| `server.go` | server: Flamenco Manager on 127.0.0.1:random, farm port 47801 (reverse proxy + `/rr/api/*`), jobs, frame uploads, video |
| `worker.go` | worker: discovery, Blender + Flamenco Worker download, runs Flamenco Worker with `RR_*` env |
| `task.go` | task runner started by Flamenco Worker (`exec` command): download packed `.blend`, run Blender, upload frames; `finish` waits for the server's video |
| `flamenco.go` | Flamenco download (pinned SHA-256), Manager config, REST client |
| `blender.go` | find installed Blenders, download portable builds from download.blender.org, recent files |
| `discovery.go` | UDP 47801 discovery, LAN-only checks |
| `gate.go`, `linux/install-worker.sh` | Linux on-demand worker: systemd socket on :47800 runs `renderranch gate` per request to start/stop `renderranch.service` |
| `update.go` | self-updater: checks GitHub while the app runs (daily/weekly/monthly/never, default weekly), installs between renders (SHA256SUMS.txt), swaps the exe and restarts with `--after-update` |
| `security.go`, `relay.go` | farm TLS certificate (fingerprint = server identity), joining (worker asks, automatically if `auto_join` and one server found; server accepts automatically if `auto_accept`, except removed names, names already paired, or >5 in 10 min; otherwise Allow click with an optional 6-digit code from a commit/reveal exchange), tokens; `frames.go` = uploaded frames must match the job's format (PNG ones are re-encoded); workers render with `--disable-autoexec` unless they trust that farm (`trusted_servers` per server ID, RR_TRUST_BLEND; `trust_next` from `--trust-files`), and setup_render.py mutes File Output nodes / redirects fluid caches / blanks outside paths then; prepare.py sets `needs_trust` (Python, outside paths, scanner refusal) and such jobs get the Flamenco worker tag that `syncTrustTags` gives trusted computers, so an untrusted worker never renders a file differently (the tag follows `flamOwner`: Flamenco worker ID -> joined computer, learned from basic auth on proxied requests; reports say Trusted only from the running Flamenco Worker); non-PNG jobs with video get PNG copies (`?video=1` uploads, `jobs/<id>/video/`) and encode.py reads only those; protoVersion 4; `pairings.go` = the worker side (`farms.json`, `renderranch join`); the worker's local relay (pinned TLS + token, task filter: only `exec rr-task render|finish`) |
| `flamenco-manager/manager-key.patch` | one patch to Flamenco Manager: refuse requests without `X-RR-Manager-Key` (random per run). Built by the release workflow; dev builds use `RR_MANAGER_PATH` |
| `tools/sign`, `scripts/sign-release.ps1` | ed25519 signature of `SHA256SUMS.txt` |
| `ui.go`, `web/` | local control page on 127.0.0.1:47800 (embedded), `/api/worker` on/off switch |
| `internal/blenderpy/` | `prepare.py` (inspect + pack), `setup_render.py` (per-task overrides, GPU), `encode.py` (MP4 via Blender's VSE) |
| `internal/flamenco/render_ranch.js` | Flamenco job type `render-ranch` (task type `render-ranch`) |

## Rules

- Product name is **RenderRanch** (one word). "Blender" only appears in descriptions ("for Blender"), per the Blender Foundation trademark guidelines.
- Everything the app writes lives in its data folder (`%LOCALAPPDATA%\RenderRanch`, `~/.local/share/renderranch`); never the registry, never next to the exe (it often sits in a synced folder).
- The `rr-task` copy must never start the UI: it opened one browser tab per task once (2026-12-05).
- A render is never "done" unless every frame file is on disk (`missingFrames`).
- Updates are only shown in the page footer, never as a popup. Nothing is ever scheduled on the OS: checks run only while the app is open.
- Release assets must keep the names `RenderRanch.exe`, `renderranch` and `SHA256SUMS.txt`: the updater of every installed copy depends on them.
- Bump `protoVersion` (main.go) whenever server and worker would stop understanding each other (including a Flamenco version change).
- The control page (`guardUI`) only answers this computer's Host/Origin, GETs only `readOnlyAPI`, and JSON POSTs for everything else; the farm port only exposes `/api/v3/version` and `/api/v3/worker/*` of Flamenco to other computers.

## Build and test

```bash
go vet ./... && GOOS=linux go vet ./...
go build -o dist/RenderRanch.exe . && GOOS=linux go build -o dist/renderranch .
```

End-to-end on one PC: start a server and a second worker with separate data folders:

```bash
dist/RenderRanch.exe --role server --no-browser --data <dirA>
dist/RenderRanch.exe --role worker --service --name Test-Worker --listen 127.0.0.1:47810 --data <dirB>
```

Then `POST /api/server/prepare {"path": ...}` and `POST /api/server/start` on 127.0.0.1:47800, and watch `GET /api/state`. Screenshots: headless Chrome with its own profile, never the user's browser.

Releases: push a `vX.Y.Z` tag. `.github/workflows/release.yml` builds both binaries (exe icon via go-winres) and the patched Flamenco Manager, writes `SHA256SUMS.txt`, and creates a **draft**. Then, on Erwin's laptop, run `powershell -File scripts\sign-release.ps1 vX.Y.Z`. It signs the list with the ed25519 seed from `.secrets/release-signing-seed.txt` (git-ignored, synced by Dropbox; never print or commit it), or else from Windows Credential Manager (PasswordVault resource `RenderRanch-Release-Signing`, user `ed25519-seed`), and publishes. Installed copies refuse unsigned releases. The public key is `releaseKey` in update.go.

Security model (keep it intact):
- **Workers:** only talk to a paired server (pinned TLS fingerprint + token), through the relay, which filters tasks.
- **Server farm port:** TLS; Host must be an IP; everything except hello/join needs a paired token; of Flamenco, only `/api/v3/version` and `/api/v3/worker/*`.
- **Manager:** needs the key.
- **Control page:** `guardUI`.
- **Linux gate:** no Origin, JSON only.
- **Adversarial reviews:** run one after any change to these files.
