#!/bin/bash
# oci-signup-helper container entrypoint (modeled on genguzzz/sbpanel).
# Downloads the release binary given by SELFHOST_VERSION (vX.Y.Z or "latest"), optionally
# via SELFHOST_MIRROR (https://...), verifies SHA-256 against checksums.txt fetched from
# github.com directly, caches it in <SELFHOST_DATA_DIR>/bin, starts the legacy shared display if asked,
# and execs the binary. Restarting the container picks up newer releases automatically.
set -euo pipefail

REPO="${SELFHOST_REPO:-genguzzz/oci-signup-helper}"
DATA_DIR="${SELFHOST_DATA_DIR:-/data}"
BIN_NAME="oci-signup-helper"
BIN_DIR="${DATA_DIR}/bin"

say() { echo "[entrypoint] $*"; }
die() { echo "[entrypoint] $*" >&2; exit 1; }

arch() {
    case "$(uname -m)" in
        x86_64 | amd64) echo amd64 ;;
        aarch64 | arm64) echo arm64 ;;
        *) die "unsupported architecture: $(uname -m)" ;;
    esac
}

# HTTPS only, redirects included
dl() { curl --proto '=https' --proto-redir '=https' "$@"; }

valid_version() {
    case "$1" in
        v[0-9]*.[0-9]*.[0-9]*) ;;
        *) return 1 ;;
    esac
    case "$1" in
        *[!0-9A-Za-z.-]*) return 1 ;;
    esac
}

case "${SELFHOST_MIRROR:-}" in
    "" | https://*) ;;
    *) die "SELFHOST_MIRROR must be an https:// URL" ;;
esac

latest_tag() {
    local url tag
    url="$(dl -fsSLI --retry 2 --max-time 15 -o /dev/null -w '%{url_effective}' "${SELFHOST_MIRROR:-}https://github.com/${REPO}/releases/latest")" || return 1
    tag="${url##*/}"
    valid_version "$tag" || return 1
    echo "$tag"
}

# Verify checksums.txt directly against github.com so a mirror cannot serve a tampered archive
fetch_checksums() {
    local out="$1" ver="$2" mirror_base="$3"
    local direct="https://github.com/${REPO}/releases/download/${ver}/checksums.txt"
    if [[ -z "${SELFHOST_MIRROR:-}" ]]; then
        dl -fsSL --retry 3 --max-time 20 -o "$out" "$direct"
        return $?
    fi
    local rc=0
    dl -fsSL --max-time 15 -o "$out" "$direct" || rc=$?
    if [[ "$rc" == "0" ]]; then
        return 0
    fi
    if [[ "$rc" == "22" ]]; then
        return 1
    fi
    say "github.com unreachable; falling back to mirror checksums.txt"
    dl -fsSL --retry 3 --max-time 20 -o "$out" "${mirror_base}/checksums.txt"
}

fetch_binary() {
    mkdir -p "$BIN_DIR"
    local have="" want="${SELFHOST_VERSION:-latest}"
    if [[ -x "${BIN_DIR}/${BIN_NAME}" && -f "${BIN_DIR}/${BIN_NAME}.version" ]]; then
        have="$(cat "${BIN_DIR}/${BIN_NAME}.version")"
    fi

    if [[ "$want" == "latest" ]]; then
        if ! want="$(latest_tag)"; then
            if [[ -n "$have" ]]; then
                say "cannot reach GitHub; running cached ${BIN_NAME} ${have}"
                return 0
            fi
            die "cannot determine latest release (set SELFHOST_VERSION or SELFHOST_MIRROR)"
        fi
    fi

    valid_version "$want" || die "invalid SELFHOST_VERSION: ${want} (expected vX.Y.Z or latest)"
    if [[ "$have" == "$want" && -x "${BIN_DIR}/${BIN_NAME}" ]]; then
        say "${BIN_NAME} ${want} (cached)"
        return 0
    fi

    local a pkg base tmp sum actual
    a="$(arch)"
    pkg="${BIN_NAME}_${want}_linux_${a}"
    base="${SELFHOST_MIRROR:-}https://github.com/${REPO}/releases/download/${want}"
    tmp="$(mktemp -d "${BIN_DIR}/.dl.XXXXXX")"
    say "downloading ${BIN_NAME} ${want} (${a})"

    if ! dl -fsSL --retry 3 --max-time 120 -o "${tmp}/${pkg}.tar.gz" "${base}/${pkg}.tar.gz" || \
       ! fetch_checksums "${tmp}/checksums.txt" "$want" "$base"; then
        rm -rf "$tmp"
        if [[ -n "$have" && -x "${BIN_DIR}/${BIN_NAME}" ]]; then
            say "download failed; falling back to cached ${BIN_NAME} ${have}"
            return 0
        fi
        die "download failed: ${base}/${pkg}.tar.gz"
    fi

    sum="$(grep -E "[[:space:]]${pkg}\.tar\.gz$" "${tmp}/checksums.txt" | awk '{print $1}' | head -n 1 || true)"
    actual="$(sha256sum "${tmp}/${pkg}.tar.gz" | awk '{print $1}')"
    if [[ -z "$sum" || "$sum" != "$actual" ]]; then
        rm -rf "$tmp"
        die "checksum mismatch for ${pkg}.tar.gz (expected=${sum:-missing} actual=${actual})"
    fi

    tar -xzf "${tmp}/${pkg}.tar.gz" -C "$tmp" "${pkg}/${BIN_NAME}"
    if [[ ! -f "${tmp}/${pkg}/${BIN_NAME}" || -L "${tmp}/${pkg}/${BIN_NAME}" ]]; then
        rm -rf "$tmp"
        die "${pkg}.tar.gz: ${BIN_NAME} is not a regular file"
    fi
    chmod 0755 "${tmp}/${pkg}/${BIN_NAME}"
    if [[ -n "$have" && -x "${BIN_DIR}/${BIN_NAME}" ]]; then
        cp -p "${BIN_DIR}/${BIN_NAME}" "${BIN_DIR}/${BIN_NAME}.prev" || true
    fi
    mv -f "${tmp}/${pkg}/${BIN_NAME}" "${BIN_DIR}/${BIN_NAME}"
    printf '%s\n' "$want" > "${BIN_DIR}/${BIN_NAME}.version"
    rm -rf "$tmp"
    say "${BIN_NAME} ${have:-none} -> ${want}"
}

# Allow explicit shell / CLI passthrough (e.g. `docker exec ... sh` or `debug`)
if [[ $# -gt 0 && "$1" != -* ]]; then
    if [[ "$1" == "debug" ]]; then
        shift
        [[ -x "${BIN_DIR}/${BIN_NAME}" ]] || fetch_binary
        exec "${BIN_DIR}/${BIN_NAME}" debug "$@"
    fi
    exec "$@"
fi

mkdir -p "${DATA_DIR}" "${DATA_DIR}/screenshots" "${DATA_DIR}/tmp" "${BIN_DIR}"
chmod 700 "${DATA_DIR}" 2>/dev/null || true

fetch_binary

DISPLAY_NUM="${SELFHOST_NOVNC_DISPLAY:-:99}"
SCREEN="${SELFHOST_NOVNC_SCREEN:-1280x900x24}"
VNC_PORT="${SELFHOST_VNC_PORT:-5900}"
NOVNC_PORT="${SELFHOST_NOVNC_PORT:-6080}"
EMBEDDED_NOVNC="${SELFHOST_NOVNC_EMBEDDED:-true}"

cleanup() {
    jobs -p | xargs -r kill 2>/dev/null || true
}
trap cleanup EXIT

# Per-session mode (default): the panel starts one private Xvfb + x11vnc per browser session on
# unix sockets only, so nothing is started here and no display number or port is shared with the host.
# The single shared display below is the legacy layout (SELFHOST_DISPLAY_MODE=shared).
if [[ "${SELFHOST_DISPLAY_MODE:-session}" == "shared" ]] && \
   [[ "${EMBEDDED_NOVNC,,}" == "true" || "${EMBEDDED_NOVNC}" == "1" ]] && [[ -n "${SELFHOST_NOVNC_URL:-}" ]]; then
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

    (
        ulimit -n 4096 2>/dev/null || true
        exec x11vnc -display "${DISPLAY_NUM}" -rfbport "${VNC_PORT}" -localhost -forever -shared -nopw -noxdamage -quiet
    ) >/tmp/x11vnc.log 2>&1 &
    sleep 0.4

    websockify --web=/usr/share/novnc "127.0.0.1:${NOVNC_PORT}" "127.0.0.1:${VNC_PORT}" >/tmp/websockify.log 2>&1 &
    sleep 0.4
fi

# Auto-detect pre-baked Camoufox stealth Firefox binary in local self-built images.
if [[ -z "${SELFHOST_CAMOUFOX_PATH:-}" && -x /opt/camoufox/camoufox-bin ]]; then
    export SELFHOST_CAMOUFOX_PATH="/opt/camoufox/camoufox-bin"
fi

# Licensed Windows fonts the image cannot ship (see Dockerfile) live in <data>/fonts; fontconfig
# reads them as the user's fonts.
if [[ -d "${DATA_DIR}/fonts" ]]; then
    mkdir -p "${HOME}/.local/share"
    ln -sfn "${DATA_DIR}/fonts" "${HOME}/.local/share/fonts"
    fc-cache "${HOME}/.local/share/fonts" >/dev/null 2>&1 || true
    say "user fonts: $(find "${DATA_DIR}/fonts" -type f \( -iname '*.ttf' -o -iname '*.otf' -o -iname '*.ttc' \) | wc -l) files in ${DATA_DIR}/fonts"
fi

exec "${BIN_DIR}/${BIN_NAME}" "$@"
