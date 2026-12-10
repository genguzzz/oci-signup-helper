#!/usr/bin/env bash
# Build the Go binary locally (cross-compiled for the server) and install it on the deployed server.
# The server needs no toolchain: it receives one static binary with the SPA embedded.
#
# Usage: scripts/deploy_go.sh [--build-only] [--force] <ssh-host> [vX.Y.Z-dev.N]
#   ssh-host      SSH alias of the deployed server (kept out of the repository)
#   version       version stamped into the binary; default: the server's current dev version + 1
#   --build-only  build dist/oci-signup-helper-linux-<arch> and stop
#   --force       replace the binary even while browser sessions are running
# Environment:
#   DEPLOY_DIR  compose directory on the server (default /opt/selfhost-helper)
#   GOARCH      target architecture (default: the server's, from `uname -m`; amd64 with --build-only)
#
# The browser driver (patchright, version in pw-driver-version.txt, matching playwright-go in
# go.mod) is uploaded once per version and architecture into <data>/pw-driver, where the binary
# finds it by default; a stamp file (<data>/pw-driver/.stamp) skips the upload when it is current.
#
# The working tree is built as it is (uncommitted changes included). The SPA is rebuilt only when
# web/ changed since the last build (vite only; types are checked before committing).
set -euo pipefail

build_only=0
force=0
while [[ "${1:-}" == --* ]]; do
    case "$1" in
        --build-only) build_only=1 ;;
        --force) force=1 ;;
        *) echo "unknown option $1" >&2; exit 2 ;;
    esac
    shift
done
host="${1:-}"
version="${2:-}"
if [[ -z "$host" && "$build_only" != 1 ]]; then
    sed -n '5,13p' "$0" >&2
    exit 2
fi
deploy_dir="${DEPLOY_DIR:-/opt/selfhost-helper}"
repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cache="${repo_root}/.cache/deploy"
mkdir -p "$cache" "${repo_root}/dist"
start=$SECONDS
step() { echo "--> $1 ($((SECONDS - start))s)"; }

# Target architecture and version come from the server unless given.
if [[ -z "${GOARCH:-}" ]]; then
    if [[ -n "$host" ]]; then
        case "$(ssh "$host" uname -m)" in
            x86_64) GOARCH=amd64 ;;
            aarch64|arm64) GOARCH=arm64 ;;
            *) echo "unsupported server architecture" >&2; exit 1 ;;
        esac
    else
        GOARCH=amd64
    fi
fi
if [[ -z "$version" && -n "$host" ]]; then
    current="$(ssh "$host" cat "${deploy_dir}/data/bin/oci-signup-helper.version" 2>/dev/null || true)"
    if [[ "$current" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+)-dev\.([0-9]+)$ ]]; then
        version="${BASH_REMATCH[1]}-dev.$((BASH_REMATCH[2] + 1))"
    elif [[ "$build_only" != 1 ]]; then
        echo "server runs '${current:-nothing}', not a dev build; pass the version (vX.Y.Z-dev.N)" >&2
        exit 2
    fi
fi
version="${version:-dev-$(git -C "$repo_root" rev-parse --short HEAD)}"

# SPA: rebuild only when web/ (tracked files and local edits) changed.
web_hash="$( (cd "$repo_root" && git ls-files -s web; git -C "$repo_root" diff -- web) | sha256sum | cut -c1-16)"
if [[ "$(cat "$cache/web-hash" 2>/dev/null)" == "$web_hash" && -f "$repo_root/web/dist/index.html" ]]; then
    step "web unchanged"
else
    lock_hash="$(sha256sum "$repo_root/web/package-lock.json" | cut -c1-16)"
    if [[ "$(cat "$cache/lock-hash" 2>/dev/null)" != "$lock_hash" || ! -d "$repo_root/web/node_modules" ]]; then
        (cd "$repo_root/web" && npm ci --no-audit --no-fund --loglevel=error)
        echo "$lock_hash" > "$cache/lock-hash"
    fi
    (cd "$repo_root/web" && npx vite build --logLevel error)
    echo "$web_hash" > "$cache/web-hash"
    step "web built"
fi
rm -rf "$repo_root/internal/webui/dist"
cp -a "$repo_root/web/dist" "$repo_root/internal/webui/dist"

tags="$(tr -d '\n' < "$repo_root/build-tags.txt"),embedweb"
out="${repo_root}/dist/oci-signup-helper-linux-${GOARCH}"
(cd "$repo_root" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" go build -trimpath -tags "$tags" \
    -ldflags "-s -w -X github.com/genguzzz/oci-signup-helper/internal/version.Stamped=${version}" \
    -o "$out" ./cmd/oci-signup-helper)
step "built ${out#"$repo_root"/} ($(du -h "$out" | cut -f1), linux/${GOARCH}, ${version})"
[[ "$build_only" == 1 ]] && exit 0

# Browser driver: the patchright wheel's driver/ (node + package/cli.js) for the server's arch.
pw_version="$(tr -d '[:space:]' < "$repo_root/pw-driver-version.txt")"
pw_stamp="patchright-${pw_version}-linux-${GOARCH}"
if [[ "$(ssh "$host" cat "${deploy_dir}/data/pw-driver/.stamp" 2>/dev/null || true)" == "$pw_stamp" ]]; then
    step "browser driver ${pw_version} already on the server"
else
    pw_tar="${cache}/${pw_stamp}.tar.gz"
    if [[ ! -s "$pw_tar" ]]; then
        case "$GOARCH" in
            amd64) plat=(--platform manylinux1_x86_64 --platform manylinux2014_x86_64 --platform manylinux_2_17_x86_64) ;;
            arm64) plat=(--platform manylinux2014_aarch64 --platform manylinux_2_17_aarch64) ;;
            *) echo "no patchright wheel for ${GOARCH}" >&2; exit 1 ;;
        esac
        tmp="$(mktemp -d)"
        trap 'rm -rf "$tmp"' EXIT
        mkdir "$tmp/wheel" "$tmp/x"
        python3 -m pip download --quiet --no-deps --only-binary=:all: "${plat[@]}" \
            --python-version 3.12 -d "$tmp/wheel" "patchright==${pw_version}"
        # Extract only driver/ (the wheel is untrusted data: nothing in it is run here).
        (cd "$tmp/x" && python3 -I -c 'import sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
z.extractall(".", [n for n in z.namelist() if n.startswith("patchright/driver/")])' "$tmp"/wheel/*.whl)
        tar -C "$tmp/x/patchright/driver" -czf "$pw_tar.part" .
        mv "$pw_tar.part" "$pw_tar"
        rm -rf "$tmp"
        trap - EXIT
    fi
    ssh "$host" "cat > '${deploy_dir}/data/.pw-driver.upload.tgz'" < "$pw_tar"
    ssh "$host" bash -s -- "$deploy_dir" "$pw_version" "$pw_stamp" <<'REMOTE'
set -euo pipefail
deploy_dir="$1"; want="$2"; stamp="$3"
dir="${deploy_dir}/data/pw-driver"
up="${deploy_dir}/data/.pw-driver.upload"
rm -rf "$up"; mkdir -p "$up"
tar -xzf "${up}.tgz" -C "$up"
rm -f "${up}.tgz"
# Wheels (zip files) do not keep the executable bit.
chmod 0755 "$up/node"
got="$("$up/node" "$up/package/cli.js" --version 2>/dev/null || true)"
[[ "$got" == *"$want"* ]] || { echo "uploaded driver reports '${got}', expected ${want}" >&2; rm -rf "$up"; exit 1; }
printf '%s\n' "$stamp" > "$up/.stamp"
chown -R 1000:1000 "$up"
rm -rf "${dir}.old"
if [[ -d "$dir" ]]; then mv "$dir" "${dir}.old"; fi
mv "$up" "$dir"
rm -rf "${dir}.old"
REMOTE
    step "browser driver ${pw_version} uploaded"
fi

gzip -1 -c "$out" | ssh "$host" "gunzip > '${deploy_dir}/data/bin/.oci-signup-helper.upload'"
step "binary uploaded"

ssh "$host" bash -s -- "$deploy_dir" "$version" "$force" <<'REMOTE'
set -euo pipefail
deploy_dir="$1"; version="$2"; force="$3"
bin="${deploy_dir}/data/bin/oci-signup-helper"
upload="${deploy_dir}/data/bin/.oci-signup-helper.upload"
container=oci-signup-helper
chmod 0755 "$upload"
got="$("$upload" --version 2>/dev/null || true)"
[[ "$got" == "$version" ]] || { echo "uploaded binary reports '${got}', expected ${version}" >&2; rm -f "$upload"; exit 1; }

browsers="$(docker exec "$container" sh -c 'cat /proc/[0-9]*/comm 2>/dev/null' | grep -cE '^(chrome|chromium|camoufox|camoufox-bin|firefox|firefox-bin)$' || true)"
if [[ "${browsers:-0}" -gt 0 && "$force" != 1 ]]; then
    echo "${browsers} browser processes are running in ${container}; rerun with --force to replace them" >&2
    rm -f "$upload"
    exit 1
fi

prev_version="$(cat "${bin}.version" 2>/dev/null || true)"
[[ -x "$bin" ]] && cp -p "$bin" "${bin}.prev"
chown 1000:1000 "$upload"
mv -f "$upload" "$bin"
printf '%s\n' "$version" > "${bin}.version"
chown 1000:1000 "${bin}.version"
rm -rf "${deploy_dir}/data/bin/dev-src"   # Python source overlay, if any
recreate() { (cd "$deploy_dir" && SELFHOST_VERSION="$1" docker compose -f docker-compose.host.yml up -d --force-recreate >/dev/null 2>&1); }
recreate "$version"

port="$(sed -n 's/^SELFHOST_LISTEN=.*:\([0-9]*\)$/\1/p' /etc/selfhost-helper/assist.env 2>/dev/null | tail -1)"
for _ in $(seq 1 90); do
    if curl -fsS --noproxy '*' -o /dev/null "http://127.0.0.1:${port:-8098}/healthz" 2>/dev/null; then
        echo "--> ${container} ready, running $(docker exec "$container" oci-signup-helper --version)"
        exit 0
    fi
    sleep 0.5
done
echo "--> ${container} did not answer /healthz; last log lines:" >&2
docker logs --tail 20 "$container" 2>&1 | sed 's/^/    /' >&2 || true
if [[ -x "${bin}.prev" && -n "$prev_version" ]]; then
    cp -p "${bin}.prev" "$bin"
    printf '%s\n' "$prev_version" > "${bin}.version"
    recreate "$prev_version"
    echo "--> rolled back to ${prev_version}" >&2
fi
exit 1
REMOTE
step "done"
