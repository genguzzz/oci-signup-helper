#!/usr/bin/env bash
# Build a dev binary on the deployed server from a pushed commit and recreate the container with it.
# The runtime image is not rebuilt and no tag or release is created; only the binary in the data volume changes.
#
# Usage: scripts/deploy_dev.sh <ssh-host> <vX.Y.Z-dev.N> [ref]
#   ssh-host  SSH alias of the deployed server (kept out of the repository)
#   version   version stamped into the binary, e.g. v1.7.0-dev.2
#   ref       pushed commit or branch to build (default: HEAD, which must already be on origin)
# Environment:
#   DEPLOY_DIR  compose directory on the server (default /opt/selfhost-helper)
#   FORCE=1     recreate even if browser sessions are running
set -euo pipefail

host="${1:-}"
version="${2:-}"
ref="${3:-HEAD}"
if [[ -z "$host" || -z "$version" ]]; then
    sed -n '5,11p' "$0" >&2
    exit 2
fi
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-dev\.[0-9]+$ ]] || { echo "version must look like vX.Y.Z-dev.N" >&2; exit 2; }

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
sha="$(git -C "$repo_root" rev-parse "$ref")"
git -C "$repo_root" fetch -q origin
if [[ -z "$(git -C "$repo_root" branch -r --contains "$sha" 2>/dev/null)" ]]; then
    echo "commit ${sha:0:7} is not on origin; push it first" >&2
    exit 1
fi
url="$(git -C "$repo_root" remote get-url origin)"
case "$url" in
    git@github.com:*) url="https://github.com/${url#git@github.com:}" ;;
esac

echo "==> building ${version} from ${sha:0:7} on ${host}"
ssh "$host" bash -s -- "$version" "$sha" "$url" "${DEPLOY_DIR:-/opt/selfhost-helper}" "${FORCE:-0}" <<'REMOTE'
set -euo pipefail
version="$1"; sha="$2"; url="$3"; deploy_dir="$4"; force="$5"
build_dir="${deploy_dir}/build/${version}"
bin_dir="${deploy_dir}/data/bin"
container=oci-signup-helper
builder=oci-signup-helper-builder:py312
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;;
esac

rm -rf "$build_dir"
mkdir -p "$build_dir"
git -C "$build_dir" init -q
git -C "$build_dir" fetch -q --depth 1 "$url" "$sha"
git -C "$build_dir" checkout -q FETCH_HEAD
echo "--> source $(git -C "$build_dir" log --oneline -1)"

echo "--> web"
docker run --rm -v "${build_dir}:/src" -w /src/web node:22-bookworm-slim \
    sh -c 'npm ci --no-audit --no-fund --loglevel=error && npm run build >/dev/null'

echo "--> builder image"
docker build -q -t "$builder" -f- "$build_dir" >/dev/null <<'DOCKERFILE'
FROM python:3.12-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends binutils && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --root-user-action=ignore -r /tmp/requirements.txt "pyinstaller>=6.10.0"
WORKDIR /src
DOCKERFILE

echo "--> binary"
docker run --rm -v "${build_dir}:/src" "$builder" \
    sh -c "python scripts/build_binary.py --version '${version}' --arch '${arch}' 2>&1 | tail -1"
binary="${build_dir}/dist/oci-signup-helper"
[[ "$(docker run --rm -v "${build_dir}:/src" "$builder" ./dist/oci-signup-helper --version)" == "$version" ]] || { echo "binary version mismatch" >&2; exit 1; }

browsers="$(docker exec "$container" sh -c 'cat /proc/[0-9]*/comm 2>/dev/null' | grep -cE '^(chrome|chromium)$' || true)"
if [[ "${browsers:-0}" -gt 0 && "$force" != "1" ]]; then
    echo "${browsers} browser processes are running in ${container}; rerun with FORCE=1 to recreate anyway" >&2
    exit 1
fi

echo "--> install"
if [[ -x "${bin_dir}/oci-signup-helper" ]]; then
    cp -p "${bin_dir}/oci-signup-helper" "${bin_dir}/oci-signup-helper.prev"
fi
install -m 0755 -o 1000 -g 1000 "$binary" "${bin_dir}/oci-signup-helper.new"
mv -f "${bin_dir}/oci-signup-helper.new" "${bin_dir}/oci-signup-helper"
printf '%s\n' "$version" > "${bin_dir}/oci-signup-helper.version"
chown 1000:1000 "${bin_dir}/oci-signup-helper.version"

echo "--> recreate"
cd "$deploy_dir"
SELFHOST_VERSION="$version" docker compose -f docker-compose.host.yml up -d --force-recreate
for _ in $(seq 1 40); do
    status="$(docker inspect -f '{{.State.Health.Status}}' "$container" 2>/dev/null || echo missing)"
    [[ "$status" == healthy ]] && break
    sleep 3
done
echo "--> ${container}: ${status}, running $(docker exec "$container" oci-signup-helper --version)"
[[ "$status" == healthy ]]
REMOTE
