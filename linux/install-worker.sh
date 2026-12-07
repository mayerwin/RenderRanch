#!/bin/sh
# Install RenderRanch as an on-demand worker service on Linux (systemd).
#
#   sudo ./install-worker.sh --user render --join [--name Garage-PC] [--server 192.168.1.20] [--allow 192.168.1.0/24] [--memory-max 24G] [--binary ./renderranch]
#
# --join asks the server to accept this computer during the install: click Allow on the
# server's page (both show the same code, to compare if you want). With --server <address>
# (needed when discovery cannot reach the server: VMs, VPNs) the worker asks by itself when
# it first runs. Without either, join later, as that user:
#   /opt/renderranch/worker/renderranch join [--name <name>] [--server <address>]
# A server you install the worker for is your farm: the worker renders its files as the
# server itself does, scripts included, and the server manages its settings.
# (--trust-files is still accepted from older instructions: it only confirms that farm.)
#
# What it sets up:
#   /opt/renderranch/renderranch          the binary for the on/off switch (owned by root)
#   /opt/renderranch/worker/renderranch   the worker's binary, owned by the rendering user so the
#                                         worker installs the server's version by itself
#   renderranch.service                   the worker (not started at boot: switch it on when needed)
#   renderranch-switch.socket             port 47800, local network only, held by systemd itself
#   renderranch-switch@.service           answers one on/off request and exits
#
# When the worker is off, no RenderRanch process runs at all. Turn it on/off:
#   curl -X POST -H 'Content-Type: application/json' -d '{"enabled":true}' http://<this-machine>:47800/api/worker
#   curl http://<this-machine>:47800/api/worker
# Uninstall: sudo ./install-worker.sh --uninstall
set -eu

USER_NAME=""
NAME=""
ALLOW="192.168.0.0/16 10.0.0.0/8 172.16.0.0/12 100.64.0.0/10"
BINARY="./renderranch"
MEMMAX=""
JOIN=""
SERVER=""
TRUST_ARG=""
UNINSTALL=0
while [ $# -gt 0 ]; do
  case "$1" in
    --user) USER_NAME="$2"; shift 2 ;;
    --name) NAME="$2"; shift 2 ;;
    --allow) ALLOW="$2"; shift 2 ;;
    --binary) BINARY="$2"; shift 2 ;;
    --memory-max) MEMMAX="$2"; shift 2 ;;
    --join) JOIN=1; shift
      case "${1:-}" in ""|--*) ;; *) echo "--join no longer takes a farm code: run it without one and click Allow on the server page" >&2; exit 2 ;; esac ;;
    --server) SERVER="$2"; shift 2 ;;
    --trust-files) TRUST_ARG=" --trust-files"; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

[ "$(id -u)" = 0 ] || { echo "run with sudo" >&2; exit 1; }
UNITS=/etc/systemd/system

if [ "$UNINSTALL" = 1 ]; then
  systemctl disable --now renderranch-switch.socket renderranch.service 2>/dev/null || true
  rm -f "$UNITS/renderranch.service" "$UNITS/renderranch-switch.socket" "$UNITS/renderranch-switch@.service"
  rm -rf /opt/renderranch
  systemctl daemon-reload
  echo "Removed. The user's downloads stay in ~/.local/share/renderranch (delete it to free the space)."
  exit 0
fi

[ -n "$USER_NAME" ] || { echo "--user is required (the account that renders)" >&2; exit 2; }
id "$USER_NAME" >/dev/null 2>&1 || { echo "no such user: $USER_NAME" >&2; exit 1; }
[ -f "$BINARY" ] || { echo "binary not found: $BINARY" >&2; exit 1; }
NAME_ARG=""
case "$NAME" in *'"'* | *'%'* | *'$'* | *'\'*) echo "--name may not contain quotes, %, dollar signs or backslashes" >&2; exit 2 ;; esac
[ -n "$NAME" ] && NAME_ARG=" --name \"$NAME\""
SERVER_ARG=""
case "$SERVER" in *[!A-Za-z0-9.:_-]*) echo "--server must be a host name or address (optionally :port)" >&2; exit 2 ;; esac
[ -n "$SERVER" ] && SERVER_ARG=" --server $SERVER"

install -D -m 755 "$BINARY" /opt/renderranch/renderranch
# The worker's own copy: it replaces itself with the server's version (signed
# releases only) and systemd restarts it. The root-owned copy above runs the
# on/off switch and is never replaced by the worker.
install -d -m 755 -o "$USER_NAME" /opt/renderranch/worker
install -m 755 -o "$USER_NAME" "$BINARY" /opt/renderranch/worker/renderranch
command -v restorecon >/dev/null 2>&1 && restorecon -R /opt/renderranch || true

JOINED=0
if [ -n "$JOIN" ]; then
  # Join as the rendering user, so the pairing lands in its own data folder.
  set -- /opt/renderranch/worker/renderranch join
  [ -n "$NAME" ] && set -- "$@" --name "$NAME"
  [ -n "$SERVER" ] && set -- "$@" --server "$SERVER"
  if runuser -u "$USER_NAME" -- "$@"; then JOINED=1; else
    echo "Joining failed (see above). The service is installed anyway; join later with:" >&2
    echo "  sudo runuser -u $USER_NAME -- /opt/renderranch/worker/renderranch join [--server <address>]" >&2
  fi
fi

# Installing for a server (--server or --join) is choosing it: a farm joined
# with an older version keeps working without a click on the worker page.
if [ -n "$JOIN$SERVER" ]; then
  if [ -n "$SERVER" ]; then
    runuser -u "$USER_NAME" -- /opt/renderranch/worker/renderranch confirm --server "$SERVER" || true
  else
    runuser -u "$USER_NAME" -- /opt/renderranch/worker/renderranch confirm || true
  fi
fi

cat > "$UNITS/renderranch.service" <<EOF
[Unit]
Description=RenderRanch worker (render farm for Blender)
After=network-online.target
Wants=network-online.target

[Service]
User=$USER_NAME
ExecStart=/opt/renderranch/worker/renderranch --role worker --service --listen 127.0.0.1:47809$NAME_ARG$SERVER_ARG$TRUST_ARG
# An update exits with code 75: systemd starts the new version.
Restart=on-failure
RestartSec=5
Nice=10
OOMScoreAdjust=300
KillMode=control-group
TimeoutStopSec=20
EOF
if [ -n "$MEMMAX" ]; then echo "MemoryMax=$MEMMAX" >> "$UNITS/renderranch.service"; fi

cat > "$UNITS/renderranch-switch.socket" <<EOF
[Unit]
Description=RenderRanch on/off switch (port 47800)

[Socket]
ListenStream=47800
Accept=yes
MaxConnections=8
IPAddressDeny=any
IPAddressAllow=127.0.0.0/8 ::1 $ALLOW

[Install]
WantedBy=sockets.target
EOF

cat > "$UNITS/renderranch-switch@.service" <<EOF
[Unit]
Description=RenderRanch on/off request

[Service]
ExecStart=/opt/renderranch/renderranch gate --unit renderranch.service --local 127.0.0.1:47809
StandardInput=socket
StandardOutput=socket
StandardError=journal
RuntimeMaxSec=30
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
EOF

systemctl daemon-reload
systemctl enable --now renderranch-switch.socket
echo "Installed. The worker is off; switch it on with:"
echo "  curl -X POST -H 'Content-Type: application/json' -d '{\"enabled\":true}' http://$(hostname):47800/api/worker"
