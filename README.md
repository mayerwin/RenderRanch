<p align="center">
  <img src="docs/logo.svg" width="96" height="96" alt="RenderRanch logo">
</p>

<h1 align="center">RenderRanch</h1>

<p align="center">
  <strong>A one-click render farm for Blender.</strong><br>
  Render one animation on every computer at home or in the studio. One app, no shared drive, no config files.
</p>

<p align="center">
  <a href="https://github.com/mayerwin/RenderRanch/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/mayerwin/RenderRanch?style=flat-square&color=E8590C&label=release"></a>
  <a href="LICENSE"><img alt="MIT licence" src="https://img.shields.io/badge/licence-MIT-E8590C?style=flat-square"></a>
  <img alt="Windows 10 and 11" src="https://img.shields.io/badge/Windows-10%20%7C%2011-E8590C?style=flat-square">
  <img alt="Linux x86-64" src="https://img.shields.io/badge/Linux-x86--64-E8590C?style=flat-square">
  <a href="https://flamenco.blender.org/"><img alt="Built on Flamenco" src="https://img.shields.io/badge/built%20on-Flamenco-4AA3FF?style=flat-square"></a>
  <img alt="No install" src="https://img.shields.io/badge/install-not%20needed-22C55E?style=flat-square">
</p>

<p align="center">
  <a href="https://github.com/mayerwin/RenderRanch/releases/latest/download/RenderRanch.exe"><b>⬇️ Download for Windows</b></a>
  &nbsp;·&nbsp;
  <a href="https://github.com/mayerwin/RenderRanch/releases/latest/download/renderranch"><b>⬇️ Download for Linux</b></a>
  &nbsp;·&nbsp;
  <a href="#-how-it-works">How it works</a>
  &nbsp;·&nbsp;
  <a href="#-linux-worker-on-demand-with-a-home-assistant-switch">Linux and Home Assistant</a>
</p>

<p align="center">
  <img src="docs/screenshots/server.png" alt="RenderRanch server page: a render in progress with the latest frame, progress bar and time left, the computers helping, and a new computer asking to join" width="100%">
</p>

RenderRanch turns the computers you already have into a render farm for Blender. The same small app runs on each of them: one is the **server** (it has the `.blend` file), the others are **workers**. They find each other on the local network, every computer gets the server's exact Blender version by itself, and the frames and the final MP4 land next to your `.blend` file.

Under the hood, [Flamenco](https://flamenco.blender.org/), Blender Studio's render farm manager, does the job scheduling. RenderRanch sets it up, moves the files itself so no shared drive is needed, and gives it a page anyone can use.

**One `RenderRanch.exe`, no installer.** It updates itself between renders (you can turn that off).

## 🚀 How it works

1. On the main computer, open **RenderRanch** and choose **Server**. Pick your `.blend` file.
2. On every other computer, open **RenderRanch** and choose **Worker**. It finds the server and joins it by itself.
3. Check the settings (frames, size, samples) and press **Start rendering**.

That's all. Every computer renders a share of the frames, and new computers can join in the middle of a render.

<p align="center"><img src="docs/screenshots/demo.gif" alt="A 72-frame Cycles test animation rendered with RenderRanch: a golden monkey head turning among glowing spheres" width="480"></p>

<p align="center">
  <img src="docs/screenshots/choose.png" alt="First screen: choose Server (I have the animation) or Worker (help render)" width="49%">
  <img src="docs/screenshots/worker.png" alt="Worker page: status, take part in renders, keep this computer usable, use the graphics card" width="49%">
</p>

## ✨ Features

- **One file, two roles.** The same executable is the server or a worker; you choose on the first screen (and can make it remember).
- **No shared drive.** The server packs the `.blend` file with its textures and sounds, sends it to each worker over the local network, and collects the frames back. No network drive, no drive letters, no paths to map.
- **Finds the server by itself** on the local network. A worker can also be pointed at the server's address when discovery is blocked (VPNs, virtual machines, some routers).
- **The same Blender everywhere.** Workers use the server's exact Blender version: if a computer doesn't have it, RenderRanch downloads the official portable build from blender.org (checksum verified) into its own folder. Nothing is installed.
- **Settings without opening Blender:** frame range and step, resolution percentage, samples (Cycles or EEVEE), GPU on/off, output folder.
- **GPU rendering** with Cycles on NVIDIA (OptiX/CUDA), AMD (HIP) and Intel Arc (oneAPI), falling back to the CPU.
- **MP4 at the end**, with the scene's sound when it has some. Frames keep the file's format (PNG, EXR, TIFF, JPEG...).
- **Checks your file first**: missing textures, no camera, caches that can't travel (fluid bakes, Alembic, VDB) are reported before you start.
- **Survives problems:** a worker that crashes or is closed gives its frames back to the others; uploads are checksummed; pause, resume and cancel at any time; render only the missing frames afterwards.
- **Keeps your computer usable:** workers render at low priority by default, and each computer has a switch to stop taking part.
- **Stays tidy:** everything the app downloads lives in one folder (`%LOCALAPPDATA%\RenderRanch` on Windows, `~/.local/share/renderranch` on Linux). Downloaded job files are deleted when the app closes, and nothing is written to the registry.
- **Windows and Linux.** Linux machines can be headless workers that you switch on only when needed, from Home Assistant or a simple HTTP call (see below).
- **Falls back to the CPU** on a computer whose GPU fails (driver or memory), so its frames still get rendered.
- **Updates itself.** While the app is open it checks GitHub once a week, and installs a new version between renders after checking its SHA-256. The period (daily, weekly, monthly, never) and the automatic install can be changed at the bottom of the page. Nothing is scheduled on your computer: when the app is closed, it does nothing. (A Linux service installed in `/opt` is updated by running the installer again.)

## ⬇️ Download

Get the latest release from the [**Releases page**](../../releases):

| System | File |
|---|---|
| Windows 10/11 (64-bit) | `RenderRanch.exe` |
| Linux (x86-64) | `renderranch` |

Put it on every computer and double-click it (on Linux: `chmod +x renderranch`, then `./renderranch`). The control page opens in your browser; it is served by the app itself, only to this computer. Each computer updates itself when it can, and the page says when one can't (for example in a read-only folder).

**First run on Windows:**
- SmartScreen may say the app is unrecognised (it is new and not code-signed): click **More info → Run anyway**.
- On the server, Windows Firewall asks whether RenderRanch may use the network: allow it on **private networks**. Workers don't need this.

## 📋 Requirements

- **Blender:** none needed on workers. The server uses the newest Blender installed on it, or downloads the latest release if there is none (you can choose another installed version on the server page).
- **Network:** all computers on the same local network. The server uses TCP and UDP port **47801**; each app's own control page is on `127.0.0.1:47800`.
- **Disk:** about 1 GB on each worker for the portable Blender, plus the packed `.blend` while rendering.

## 💡 Tips

- **Big files:** the packed `.blend` is sent once to each worker per render, then reused for every frame it renders.
- **Simulations and caches:** bake fluids, cloth and particles into the file, or convert them to meshes, so every computer renders the same thing. RenderRanch warns about caches it can't send.
- **Laptops:** the app keeps Windows from going to sleep while it runs, but closing the lid can still put a laptop to sleep, depending on its power settings.

## 🐧 Linux worker on demand (with a Home Assistant switch)

A Linux machine (a home server, a VM) can be a worker that you switch on only when you need it:

```bash
sudo sh linux/install-worker.sh --user render --name Garage-PC --server 192.168.1.20 --binary ./renderranch
```

The worker joins the server by itself the first time it runs (`--server` is optional: it pins that server and helps when discovery can't reach it, e.g. from a VM; `--join` joins right away, during the install). The script installs the binary in `/opt/renderranch` and three systemd units. The worker service does not start at boot. Port 47800 is held by systemd itself and answers on/off requests from the local network (narrow it with `--allow 192.168.1.10/32`):

```bash
curl -X POST -H 'Content-Type: application/json' -d '{"enabled":true}' http://garage-pc:47800/api/worker   # start
curl http://garage-pc:47800/api/worker                                   # {"enabled":true,"status":"ready",...}
curl -X POST -H 'Content-Type: application/json' -d '{"enabled":false}' http://garage-pc:47800/api/worker  # stop
```

**Off means off:** the service is stopped, so no RenderRanch, Flamenco or Blender process runs at all. Options: `--memory-max 24G` caps its RAM, and `--uninstall` removes it.

Home Assistant's built-in [RESTful switch](https://www.home-assistant.io/integrations/switch.rest/) can drive it:

```yaml
switch:
  - platform: rest
    name: RenderRanch worker
    resource: http://garage-pc:47800/api/worker
    body_on: '{"enabled": true}'
    body_off: '{"enabled": false}'
    is_on_template: "{{ value_json.enabled }}"
    headers:
      Content-Type: application/json
```

## 🔧 Under the hood

RenderRanch drives [Flamenco](https://flamenco.blender.org/), the open-source render farm manager from Blender Studio, and hides its setup:

- The server runs Flamenco Manager on the server itself, and puts its own port in front of it, next to RenderRanch's file service.
- Workers run the official Flamenco Worker. Each task runs RenderRanch's small task runner, which downloads the packed `.blend`, renders with Blender in the background, and uploads each frame as soon as it is saved. This is why no shared storage is needed, which Flamenco otherwise requires.
- The last task checks that every frame arrived, then the server builds the MP4 with Blender's own video encoder.

| Port | Where | What |
|---|---|---|
| 47800/tcp | every computer, `127.0.0.1` only | the app's control page (on a Linux service: the on/off switch, see above) |
| 47801/tcp | server | the farm: TLS, joined computers only |
| 47801/udp | server | discovery (workers ask, the server answers) |

## 🔒 Security

A render farm hands work from one computer to others, so RenderRanch is built so that no computer in the farm, and nothing else, can use it to run programs on another one:

- **Joining is automatic by default, and can be approved by hand.** A new worker joins the only server it finds, and the server accepts it. Turn off **Join the server automatically** on the worker to pick the server yourself, and **Accept new computers automatically** on the server to approve each one with **Allow**, like pairing a Bluetooth device: both pages then show the same 6-digit code, and comparing them proves no other device answered in the server's place. Even with automatic accepting, a computer you removed, or one using the name of a computer already in the farm, needs your click. After joining, the worker only talks to that server, over TLS checked against the server's key, with its own secret token.
- **Workers run only render tasks.** Flamenco Worker can run any program its Manager names, so every task goes through a filter on the worker: only RenderRanch's own render and finish steps get through.
- **A .blend from another computer can't run programs on a worker.** Workers render with Blender's script auto-run turned off (Python drivers and scripts inside the file don't run), with the file's other outputs (File Output nodes, fluid caches) sent to a scratch folder, and without reading files outside the packed .blend: a file that points at a network share is refused before Blender opens it. A server can't make a worker run a Blender older than 4.2.
- **No render comes out different.** The server checks each file before rendering: one that runs Python (scripted drivers, add-on scripts) or reads files outside the .blend (a network share, another drive) goes only to computers that trust the farm's files, so it renders exactly as in Blender. The server's own computer always does. The render card says which computers don't trust the farm yet and can ask them: each one shows the request on its own page, where someone says yes (**Trust this farm's files**, or `--trust-files` on Linux). Trust goes to that one farm, not to every server, and forgetting the farm takes it back.
- **Workers send only frames to the server.** The server never runs anything a worker sends. It stores only the frames it asked for, under names it chooses, after checking each one is an image of the expected format. PNG frames are rewritten by the app itself. For other formats (EXR, TIFF, JPEG...), workers also send a PNG copy of each frame, rewritten the same way, and the video is made from those copies, so the server's Blender only ever reads images the app wrote.
- **The Manager is locked.** RenderRanch uses Flamenco Manager built from the official source with one small patch ([`flamenco-manager/manager-key.patch`](flamenco-manager/manager-key.patch)). It refuses every request that does not carry a random key only RenderRanch knows, so neither another program nor a web page can use its API on the server. The build comes from the RenderRanch release, made by the [release workflow](.github/workflows/release.yml) from that source.
- **Web pages can't drive it.** The control page only answers this computer, checks the address and origin of every request, and accepts changes only as JSON. That blocks the tricks a web page could use (cross-site requests, DNS rebinding). The worker's local relay and the Linux switch refuse browsers the same way.
- **Signed updates.** Each release's checksum list is signed, for that version, with a key that never goes to GitHub. The app refuses an update or a Manager build without a valid signature, even if the GitHub account or the build were compromised, and an old release can't be passed off as a new one.
- **On the local network only.** The farm answers private addresses only (192.168.x, 10.x, 172.16-31.x, 100.64.x).

What to keep in mind:

- **With automatic accepting on, any device on your network can join and receive the .blend files you render.** It can't run anything on the server, and you can remove it, but it sees your scenes. On a network you share with people you don't know, turn automatic accepting off.
- **A rogue server could use a worker that joined it** to render its own files: CPU, GPU and disk time, but no programs run (unless you turned on **Trust this farm's files** for it). Blender itself reads those files, so keep Blender updated (the server picks the version). If more than one server is on the network, a worker doesn't join any by itself: you choose.
- **Frames in other formats than PNG** (EXR, TIFF, JPEG...) are kept exactly as the worker rendered them, so a device that joined could send a crafted one. The app itself never opens them, but your image viewer or compositor does: it would need a flaw there. Keep those programs updated, or turn automatic accepting off.
- **Local network only.** Don't forward port 47801 from your router or expose it to networks you don't trust.
- **Programs already running on a computer** (malware) are out of scope: they could use the farm through that computer.
- **The Linux switch** can be used by any device it allows (`--allow` narrows it), never by web pages.

Found a problem? Please [open an issue](https://github.com/mayerwin/RenderRanch/issues).

## 🛠️ Build from source

Needs Go 1.26 or newer.

```bash
go build -o dist/RenderRanch.exe .                       # Windows
GOOS=linux GOARCH=amd64 go build -o dist/renderranch .   # Linux
```

Useful flags: `--role server|worker`, `--service` (no browser, for services), `--no-browser`, `--listen 127.0.0.1:47800`, `--server 192.168.1.20` (skip discovery), `--name Office-PC`, `--data <folder>`.

## 🙏 Credits

- [Flamenco](https://flamenco.blender.org/) by Blender Studio (GPL-3.0). Flamenco Worker is downloaded from flamenco.blender.org. The Flamenco Manager in each release is built from the official source plus [`flamenco-manager/manager-key.patch`](flamenco-manager/manager-key.patch) (GPL-3.0, like Flamenco).
- [Blender](https://www.blender.org/) by the Blender Foundation (GPL), downloaded from blender.org when needed. RenderRanch is an independent project, not made or endorsed by the Blender Foundation.
- [ulikunitz/xz](https://github.com/ulikunitz/xz) (BSD-3-Clause) and [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) (BSD-3-Clause).

## 📄 License

[MIT](LICENSE) © 2026 Erwin Mayer
