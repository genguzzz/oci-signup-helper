#!/bin/bash
set -euo pipefail

DISPLAY_NUM="${SELFHOST_NOVNC_DISPLAY:-:99}"
SCREEN="${SELFHOST_NOVNC_SCREEN:-1280x900x24}"
VNC_PORT="${SELFHOST_VNC_PORT:-5900}"
NOVNC_PORT="${SELFHOST_NOVNC_PORT:-6080}"
EMBEDDED_NOVNC="${SELFHOST_NOVNC_EMBEDDED:-true}"

mkdir -p "${SELFHOST_DATA_DIR:-/data}" "${SELFHOST_DATA_DIR:-/data}/screenshots" "${SELFHOST_DATA_DIR:-/data}/tmp"
chmod 700 "${SELFHOST_DATA_DIR:-/data}" 2>/dev/null || true

cleanup() {
    jobs -p | xargs -r kill 2>/dev/null || true
}
trap cleanup EXIT

if [[ "${EMBEDDED_NOVNC,,}" == "true" || "${EMBEDDED_NOVNC}" == "1" ]] && [[ -n "${SELFHOST_NOVNC_URL:-}" ]]; then
    # Clean stale X lock files from ungraceful container restarts
    display_id="${DISPLAY_NUM#:}"
    rm -f "/tmp/.X${display_id}-lock" "/tmp/.X11-unix/X${display_id}" 2>/dev/null || true

    Xvfb "${DISPLAY_NUM}" -screen 0 "${SCREEN}" -nolisten tcp -ac >/tmp/xvfb.log 2>&1 &
    for _ in $(seq 1 30); do
        if [[ -S "/tmp/.X11-unix/X${display_id}" ]]; then
            break
        fi
        sleep 0.2
    done

    export DISPLAY="${DISPLAY_NUM}"

    if command -v fluxbox >/dev/null 2>&1; then
        fluxbox >/tmp/fluxbox.log 2>&1 &
        sleep 0.3
    fi

    x11vnc -display "${DISPLAY_NUM}" -rfbport "${VNC_PORT}" -localhost -forever -shared -nopw -quiet >/tmp/x11vnc.log 2>&1 &
    sleep 0.4

    websockify --web=/usr/share/novnc "127.0.0.1:${NOVNC_PORT}" "127.0.0.1:${VNC_PORT}" >/tmp/websockify.log 2>&1 &
    sleep 0.4
fi

exec python -m selfhost_helper "$@"
