#!/usr/bin/env bash
# Build a dev binary on the deployed server and recreate the container with it.
# The runtime image is not rebuilt and no tag or release is created; only the binary in the data volume changes.
#
# Usage: scripts/deploy_dev.sh [--local] [--full] [--build-only] <ssh-host> [vX.Y.Z-dev.N] [ref]
#   ssh-host      SSH alias of the deployed server (kept out of the repository)
#   version       version stamped into the binary; default: the server's current dev version + 1
#   ref           commit to build (default HEAD); it must be on origin unless --local
#   --local       build the working tree as it is, uncommitted tracked changes included, nothing pushed
#   --full        rebuild the binary even when a source overlay would do
#   --build-only  build, but leave the running container alone
# Environment:
#   DEPLOY_DIR  compose directory on the server (default /opt/selfhost-helper)
#   FORCE=1     recreate even if browser sessions are running
#
# Speed: the source travels as a git bundle over ssh (no GitHub round trip) into a persistent
# work tree on the server. The SPA is rebuilt (vite only) when web/ changed, `npm ci` only when
# package-lock.json changed. The binary is rebuilt only when requirements.txt or the packaging
# scripts changed, or the installed binary is not this script's last build; otherwise backend/,
# tools/ and the SPA are copied next to it as a source overlay (scripts/entry_bin.py) and the
# container restarts. If the overlay does not come up, it falls back to a full build. Readiness
# is checked on /healthz, not the 30 s container health check. Releases (release.yml) are unaffected.
set -euo pipefail

local_tree=0
build_only=0
full=0
while [[ "${1:-}" == --* ]]; do
    case "$1" in
        --local) local_tree=1 ;;
        --build-only) build_only=1 ;;
        --full) full=1 ;;
        *) echo "unknown option $1" >&2; exit 2 ;;
    esac
    shift
done
host="${1:-}"
version="${2:-}"
ref="${3:-HEAD}"
if [[ -z "$host" ]]; then
    sed -n '5,14p' "$0" >&2
    exit 2
fi
deploy_dir="${DEPLOY_DIR:-/opt/selfhost-helper}"

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "$local_tree" == 1 ]]; then
    # A commit object of the working tree (tracked files) without touching the index or stash list.
    sha="$(git -C "$repo_root" stash create 2>/dev/null || true)"
    sha="${sha:-$(git -C "$repo_root" rev-parse HEAD)}"
    label="working tree on $(git -C "$repo_root" rev-parse --short HEAD)"
else
    sha="$(git -C "$repo_root" rev-parse "$ref")"
    git -C "$repo_root" fetch -q origin
    if [[ -z "$(git -C "$repo_root" branch -r --contains "$sha" 2>/dev/null)" ]]; then
        echo "commit ${sha:0:7} is not on origin; push it first, or use --local" >&2
        exit 1
    fi
    label="$(git -C "$repo_root" log --oneline -1 "$sha")"
fi

if [[ -z "$version" ]]; then
    current="$(ssh "$host" cat "${deploy_dir}/data/bin/oci-signup-helper.version" 2>/dev/null || true)"
    if [[ "$current" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+)-dev\.([0-9]+)$ ]]; then
        version="${BASH_REMATCH[1]}-dev.$((BASH_REMATCH[2] + 1))"
    else
        echo "server runs '${current:-nothing}', not a dev build; pass the version (vX.Y.Z-dev.N)" >&2
        exit 2
    fi
fi
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-dev\.[0-9]+$ ]] || { echo "version must look like vX.Y.Z-dev.N" >&2; exit 2; }

bundle="$(mktemp)"
trap 'rm -f "$bundle"; git -C "$repo_root" update-ref -d refs/deploy/dev 2>/dev/null || true' EXIT
git -C "$repo_root" update-ref refs/deploy/dev "$sha"
git -C "$repo_root" bundle create -q "$bundle" refs/deploy/dev

echo "==> ${version} from ${label} on ${host}"
start=$SECONDS
ssh "$host" "cat > /tmp/oci-dev.bundle" < "$bundle"
ssh "$host" bash -s -- "$version" "$deploy_dir" "${FORCE:-0}" "$build_only" "$full" <<'REMOTE'
set -euo pipefail
version="$1"; deploy_dir="$2"; force="$3"; build_only="$4"; full="$5"
work="${deploy_dir}/build/dev"
cache="${work}/.dev-cache"
bin_dir="${deploy_dir}/data/bin"
bin="${bin_dir}/oci-signup-helper"
overlay="${bin_dir}/dev-src"
container=oci-signup-helper
builder=oci-signup-helper-builder:py312
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
port="$(sed -n 's/^SELFHOST_LISTEN=.*:\([0-9]*\)$/\1/p' /etc/selfhost-helper/assist.env 2>/dev/null | tail -1)"
port="${port:-8098}"
t0=$SECONDS
step() { echo "--> $1 ($((SECONDS - t0))s)"; }

mkdir -p "$work"
[[ -d "$work/.git" ]] || git -C "$work" init -q
git -C "$work" fetch -q -f /tmp/oci-dev.bundle refs/deploy/dev:refs/deploy/dev
git -C "$work" checkout -q -f --detach refs/deploy/dev
# Keep the caches: node_modules, the last SPA build and the stamps.
git -C "$work" clean -q -fdx -e web/node_modules -e web/dist -e .dev-cache
rm -f /tmp/oci-dev.bundle
mkdir -p "$cache"
step "source $(git -C "$work" rev-parse --short HEAD)"

web_tree="$(git -C "$work" rev-parse HEAD:web)"
lock_hash="$(sha256sum "$work/web/package-lock.json" | cut -c1-16)"
if [[ "$(cat "$cache/web-tree" 2>/dev/null)" == "$web_tree" && -f "$work/web/dist/index.html" ]]; then
    step "web unchanged"
else
    npm_ci=""
    [[ "$(cat "$cache/lock-hash" 2>/dev/null)" == "$lock_hash" && -d "$work/web/node_modules" ]] \
        || npm_ci="npm ci --no-audit --no-fund --loglevel=error &&"
    # Type checking already ran before the commit; vite alone is enough here.
    docker run --rm -v "${work}:/src" -w /src/web node:22-bookworm-slim \
        sh -c "${npm_ci} npx vite build --logLevel error"
    echo "$lock_hash" > "$cache/lock-hash"
    echo "$web_tree" > "$cache/web-tree"
    step "web built${npm_ci:+ (dependencies reinstalled)}"
fi

# Anything that changes what is frozen into the binary forces a full build.
deps_hash="$(cat "$work/requirements.txt" "$work/scripts/entry_bin.py" "$work/scripts/build_binary.py" | sha256sum | cut -c1-16)"
installed="$(cat "${bin}.version" 2>/dev/null || true)"
mode=overlay
if [[ "$full" == 1 || ! -x "$bin" || "$installed" != "$(cat "$cache/bin-version" 2>/dev/null)" \
      || "$deps_hash" != "$(cat "$cache/bin-deps" 2>/dev/null)" ]]; then
    mode=full
fi

check_browsers() {
    local n
    n="$(docker exec "$container" sh -c 'cat /proc/[0-9]*/comm 2>/dev/null' | grep -cE '^(chrome|chromium)$' || true)"
    if [[ "${n:-0}" -gt 0 && "$force" != "1" ]]; then
        echo "${n} browser processes are running in ${container}; rerun with FORCE=1 to replace anyway" >&2
        exit 1
    fi
}

wait_ready() {
    # The container health check only runs every 30 s; ask the panel directly.
    sleep 1
    for _ in $(seq 1 90); do
        curl -fsS --noproxy '*' -o /dev/null "http://127.0.0.1:${port}/healthz" 2>/dev/null && return 0
        sleep 0.5
    done
    return 1
}

full_build() {
    docker build -q -t "$builder" -f- "$work" >/dev/null <<'DOCKERFILE'
FROM python:3.12-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends binutils && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --root-user-action=ignore -r /tmp/requirements.txt "pyinstaller>=6.10.0"
WORKDIR /src
DOCKERFILE
    docker run --rm -v "${work}:/src" "$builder" \
        sh -c "python scripts/build_binary.py --dev --version '${version}' --arch '${arch}' 2>&1 | tail -1"
    step "binary built"
    [[ "$build_only" == 1 ]] && { echo "--> build only: container untouched"; exit 0; }
    check_browsers
    [[ -x "$bin" ]] && cp -p "$bin" "${bin}.prev"
    install -m 0755 -o 1000 -g 1000 "$work/dist/oci-signup-helper" "${bin}.new"
    mv -f "${bin}.new" "$bin"
    printf '%s\n' "$version" > "${bin}.version"
    chown 1000:1000 "${bin}.version"
    rm -rf "$overlay"
    echo "$version" > "$cache/bin-version"
    echo "$deps_hash" > "$cache/bin-deps"
    (cd "$deploy_dir" && SELFHOST_VERSION="$version" docker compose -f docker-compose.host.yml up -d --force-recreate >/dev/null 2>&1)
}

if [[ "$mode" == overlay ]]; then
    [[ "$build_only" == 1 ]] && { echo "--> build only: overlay ready to copy, container untouched"; exit 0; }
    check_browsers
    # Python source and the SPA go next to the unchanged binary; scripts/entry_bin.py loads them.
    tmp="${bin_dir}/.dev-src.new"
    rm -rf "$tmp"
    mkdir -p "$tmp/web"
    cp -a "$work/backend" "$work/tools" "$tmp/"
    cp -a "$work/web/dist" "$tmp/web/dist"
    printf '"""Runtime version metadata (dev source overlay)."""\n\n__version__ = %s\n' "'${version}'" > "$tmp/backend/_version.py"
    printf '%s\n' "$installed" > "$tmp/BASE"
    chown -R 1000:1000 "$tmp"
    rm -rf "$overlay"
    mv "$tmp" "$overlay"
    docker restart -t 5 "$container" >/dev/null
    if wait_ready; then
        step "${container} ready, running $(docker exec "$container" oci-signup-helper --version) (source overlay on ${installed})"
        exit 0
    fi
    echo "--> overlay did not come up; falling back to a full build" >&2
    docker logs --tail 15 "$container" 2>&1 | sed 's/^/    /' >&2
    rm -rf "$overlay"
fi

full_build
wait_ready || { echo "${container} did not answer /healthz" >&2; docker logs --tail 20 "$container" >&2; exit 1; }
step "${container} ready, running $(docker exec "$container" oci-signup-helper --version) (full build)"
REMOTE
echo "==> done in $((SECONDS - start))s"
