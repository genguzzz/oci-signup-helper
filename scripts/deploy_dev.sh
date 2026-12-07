#!/usr/bin/env bash
# Build a dev binary on the deployed server and recreate the container with it.
# The runtime image is not rebuilt and no tag or release is created; only the binary in the data volume changes.
#
# Usage: scripts/deploy_dev.sh [--local] [--build-only] <ssh-host> [vX.Y.Z-dev.N] [ref]
#   ssh-host      SSH alias of the deployed server (kept out of the repository)
#   version       version stamped into the binary; default: the server's current dev version + 1
#   ref           commit to build (default HEAD); it must be on origin unless --local
#   --local       build the working tree as it is, uncommitted tracked changes included, nothing pushed
#   --build-only  build and check the binary, but leave the running container alone
# Environment:
#   DEPLOY_DIR  compose directory on the server (default /opt/selfhost-helper)
#   FORCE=1     recreate even if browser sessions are running
#
# Speed: the source travels as a git bundle over ssh (no GitHub round trip) into a persistent
# work tree on the server, so a checkout touches only changed files. The SPA is rebuilt only when
# web/ changed, `npm ci` runs only when package-lock.json changed, and the binary skips the
# release tarball. Release builds (release.yml) are unaffected.
set -euo pipefail

local_tree=0
build_only=0
while [[ "${1:-}" == --* ]]; do
    case "$1" in
        --local) local_tree=1 ;;
        --build-only) build_only=1 ;;
        *) echo "unknown option $1" >&2; exit 2 ;;
    esac
    shift
done
host="${1:-}"
version="${2:-}"
ref="${3:-HEAD}"
if [[ -z "$host" ]]; then
    sed -n '5,13p' "$0" >&2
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
ssh "$host" bash -s -- "$version" "$deploy_dir" "${FORCE:-0}" "$build_only" <<'REMOTE'
set -euo pipefail
version="$1"; deploy_dir="$2"; force="$3"; build_only="$4"
work="${deploy_dir}/build/dev"
bin_dir="${deploy_dir}/data/bin"
container=oci-signup-helper
builder=oci-signup-helper-builder:py312
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
t0=$SECONDS
step() { echo "--> $1 ($((SECONDS - t0))s)"; }

mkdir -p "$work"
[[ -d "$work/.git" ]] || git -C "$work" init -q
git -C "$work" fetch -q -f /tmp/oci-dev.bundle refs/deploy/dev:refs/deploy/dev
git -C "$work" checkout -q -f --detach refs/deploy/dev
# Keep the caches: node_modules, the last SPA build and its stamps.
git -C "$work" clean -q -fdx -e web/node_modules -e web/dist -e .dev-cache
rm -f /tmp/oci-dev.bundle
mkdir -p "$work/.dev-cache"
step "source $(git -C "$work" rev-parse --short HEAD)"

web_tree="$(git -C "$work" rev-parse HEAD:web)"
lock_hash="$(sha256sum "$work/web/package-lock.json" | cut -c1-16)"
if [[ "$(cat "$work/.dev-cache/web-tree" 2>/dev/null)" == "$web_tree" && -f "$work/web/dist/index.html" ]]; then
    step "web unchanged, reusing the last build"
else
    npm_ci=""
    [[ "$(cat "$work/.dev-cache/lock-hash" 2>/dev/null)" == "$lock_hash" && -d "$work/web/node_modules" ]] \
        || npm_ci="npm ci --no-audit --no-fund --loglevel=error &&"
    docker run --rm -v "${work}:/src" -w /src/web node:22-bookworm-slim \
        sh -c "${npm_ci} npm run build >/dev/null"
    echo "$lock_hash" > "$work/.dev-cache/lock-hash"
    echo "$web_tree" > "$work/.dev-cache/web-tree"
    step "web built${npm_ci:+ (dependencies reinstalled)}"
fi

# Cached by docker; rebuilt only when requirements.txt changes.
docker build -q -t "$builder" -f- "$work" >/dev/null <<'DOCKERFILE'
FROM python:3.12-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends binutils && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --root-user-action=ignore -r /tmp/requirements.txt "pyinstaller>=6.10.0"
WORKDIR /src
DOCKERFILE

docker run --rm -v "${work}:/src" "$builder" \
    sh -c "python scripts/build_binary.py --dev --version '${version}' --arch '${arch}' 2>&1 | tail -1"
binary="${work}/dist/oci-signup-helper"
step "binary built"
if [[ "$build_only" == 1 ]]; then
    echo "--> build only: ${binary} ($(du -h "$binary" | cut -f1)), container untouched"
    exit 0
fi

browsers="$(docker exec "$container" sh -c 'cat /proc/[0-9]*/comm 2>/dev/null' | grep -cE '^(chrome|chromium)$' || true)"
if [[ "${browsers:-0}" -gt 0 && "$force" != "1" ]]; then
    echo "${browsers} browser processes are running in ${container}; rerun with FORCE=1 to recreate anyway" >&2
    exit 1
fi

if [[ -x "${bin_dir}/oci-signup-helper" ]]; then
    cp -p "${bin_dir}/oci-signup-helper" "${bin_dir}/oci-signup-helper.prev"
fi
install -m 0755 -o 1000 -g 1000 "$binary" "${bin_dir}/oci-signup-helper.new"
mv -f "${bin_dir}/oci-signup-helper.new" "${bin_dir}/oci-signup-helper"
printf '%s\n' "$version" > "${bin_dir}/oci-signup-helper.version"
chown 1000:1000 "${bin_dir}/oci-signup-helper.version"

cd "$deploy_dir"
SELFHOST_VERSION="$version" docker compose -f docker-compose.host.yml up -d --force-recreate >/dev/null 2>&1
for _ in $(seq 1 60); do
    status="$(docker inspect -f '{{.State.Health.Status}}' "$container" 2>/dev/null || echo missing)"
    [[ "$status" == healthy ]] && break
    sleep 2
done
step "${container}: ${status}, running $(docker exec "$container" oci-signup-helper --version)"
[[ "$status" == healthy ]]
REMOTE
echo "==> done in $((SECONDS - start))s"
