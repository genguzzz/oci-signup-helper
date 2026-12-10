# syntax=docker/dockerfile:1
# oci-signup-helper runtime image (modeled on genguzzz/sbpanel).
# It holds NO application code: only the Chromium + Xvnc (TigerVNC, falls back to Xvfb + x11vnc) + noVNC runtime base
# and the patchright browser driver (SELFHOST_PW_DRIVER_DIR=/opt/pw-driver).
# On container start, the entrypoint downloads the release binary specified by SELFHOST_VERSION
# (default: latest), verifies it against checksums.txt, caches it in /data/bin, and runs it.
# Restarting the container picks up newer releases without rebuilding the Docker image.
# Set SELFHOST_VERSION=vX.Y.Z to pin a release, or SELFHOST_MIRROR=https://... for a mirror.

# --- Browser driver: the patchright wheel's driver/ (node + package/cli.js) of the version in
# pw-driver-version.txt, as scripts/deploy_go.sh prepares it. Python is used only here, to fetch
# the wheel and unzip it; nothing from the wheel runs in this stage. It runs on the build platform
# and picks the wheel of the target architecture.
FROM --platform=$BUILDPLATFORM python:3.13-slim-bookworm AS pwdriver
ARG TARGETARCH
COPY pw-driver-version.txt /tmp/pw-driver-version.txt
RUN set -eux; \
    ver="$(tr -d '[:space:]' < /tmp/pw-driver-version.txt)"; \
    case "${TARGETARCH}" in \
      amd64) plat="--platform manylinux1_x86_64 --platform manylinux2014_x86_64 --platform manylinux_2_17_x86_64" ;; \
      arm64) plat="--platform manylinux2014_aarch64 --platform manylinux_2_17_aarch64" ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    mkdir -p /tmp/wheel /tmp/x; \
    pip download --quiet --no-cache-dir --no-deps --only-binary=:all: $plat \
      --python-version 3.12 -d /tmp/wheel "patchright==${ver}"; \
    cd /tmp/x; \
    python3 -I -c 'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1]); z.extractall(".", [n for n in z.namelist() if n.startswith("patchright/driver/")])' /tmp/wheel/*.whl; \
    mv /tmp/x/patchright/driver /opt/pw-driver; \
    chmod 0755 /opt/pw-driver/node; \
    echo "$ver" > /opt/pw-driver/.version

# Unmodified Playwright driver of the same protocol version for Camoufox (stealth Firefox):
# Patchright patches Chromium CDP internals (_sessionForFrame) that do not exist on Firefox/Juggler.
FROM --platform=$BUILDPLATFORM python:3.13-slim-bookworm AS pwfirefox
ARG TARGETARCH
COPY pw-driver-version.txt /tmp/pw-driver-version.txt
RUN set -eux; \
    ver="$(tr -d '[:space:]' < /tmp/pw-driver-version.txt)"; \
    case "${TARGETARCH}" in \
      amd64) plat="--platform manylinux1_x86_64 --platform manylinux2014_x86_64 --platform manylinux_2_17_x86_64" ;; \
      arm64) plat="--platform manylinux2014_aarch64 --platform manylinux_2_17_aarch64" ;; \
      *) echo "unsupported arch: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    mkdir -p /tmp/pw-wheel /tmp/pw-x; \
    pip download --quiet --no-cache-dir --no-deps --only-binary=:all: $plat \
      --python-version 3.12 -d /tmp/pw-wheel "playwright==${ver}"; \
    cd /tmp/pw-x; \
    python3 -I -c 'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1]); z.extractall(".", [n for n in z.namelist() if n.startswith("playwright/driver/")])' /tmp/pw-wheel/*.whl; \
    mv /tmp/pw-x/playwright/driver /opt/pw-firefox-driver; \
    rm -f /opt/pw-firefox-driver/node && ln -s /opt/pw-driver/node /opt/pw-firefox-driver/node; \
    echo "$ver" > /opt/pw-firefox-driver/.version

# --- Runtime
FROM debian:bookworm-slim AS runtime

LABEL org.opencontainers.image.title="oci-signup-helper" \
      org.opencontainers.image.description="Runtime image for oci-signup-helper (Chromium + noVNC): auto-downloads and runs the latest verified release binary" \
      org.opencontainers.image.source="https://github.com/genguzzz/oci-signup-helper" \
      org.opencontainers.image.licenses="MIT"

ENV DEBIAN_FRONTEND=noninteractive \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
    SELFHOST_PW_DRIVER_DIR=/opt/pw-driver \
    SELFHOST_CHROMIUM_PATH=/usr/local/bin/chromium \
    SELFHOST_REPO=genguzzz/oci-signup-helper \
    SELFHOST_VERSION=latest \
    SELFHOST_MIRROR= \
    SELFHOST_LISTEN=0.0.0.0:8098 \
    SELFHOST_ALLOW_NON_LOCAL=true \
    SELFHOST_DATA_DIR=/data \
    SELFHOST_DISPLAY_MODE=session \
    SELFHOST_NOVNC_EMBEDDED=true \
    SELFHOST_NOVNC_URL=http://127.0.0.1:6080/vnc.html \
    SELFHOST_NOVNC_DISPLAY=:99 \
    SELFHOST_BROWSER_HEADLESS=false \
    SELFHOST_BROWSER_KERNEL=cloakbrowser \
    PATH=/data/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

COPY --from=pwdriver /opt/pw-driver /opt/pw-driver

# Runtime tools + virtual display + noVNC stack + fonts + Chromium & Firefox/Camoufox system deps,
# then the Chromium build of this driver version, installed by the driver's own CLI.
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      tar \
      unzip \
      tini \
      xvfb \
      x11vnc \
      tigervnc-standalone-server \
      novnc \
      websockify \
      fluxbox \
      x11-xserver-utils \
      libgtk-3-0 \
      libdbus-glib-1-2 \
      libxt6 \
      libasound2 \
      libx11-xcb1 \
      libpci3 \
      libegl1 \
      libgl1-mesa-dri \
      libxcomposite1 \
      libxdamage1 \
      libxfixes3 \
      libxrandr2 \
      libgbm1 \
      libpango-1.0-0 \
      libcairo2 \
      fonts-liberation \
      fonts-liberation2 \
      fonts-dejavu-core \
      fonts-dejavu-extra \
      fonts-freefont-ttf \
      fonts-noto-core \
      fonts-noto-color-emoji \
      fonts-noto-cjk \
      fonts-ipafont-gothic \
      fonts-wqy-zenhei \
    && want="$(cat /opt/pw-driver/.version)" \
    && /opt/pw-driver/node /opt/pw-driver/package/cli.js --version | grep -F "$want" \
    && /opt/pw-driver/node /opt/pw-driver/package/cli.js install-deps chromium \
    && /opt/pw-driver/node /opt/pw-driver/package/cli.js install --no-shell chromium \
    && CHROME_BIN="$(find /ms-playwright -maxdepth 4 -type f -name chrome | head -n 1)" \
    && test -n "$CHROME_BIN" \
    && ln -sf "$CHROME_BIN" /usr/local/bin/chromium \
    && rm -rf /var/lib/apt/lists/*

# Windows font set: the browser presents itself as Windows, and font probes (ThreatMetrix on the
# payment step, hCaptcha) measure which fonts exist. Included here:
#  - Microsoft's core fonts for the web (Verdana, Georgia, Trebuchet MS, Comic Sans MS, Impact,
#    Arial Black, Webdings, ...), fetched by ttf-mscorefonts-installer under their EULA;
#  - Carlito and Caladea (metric-compatible Calibri and Cambria) + Liberation 2 / DejaVu / CJK;
#  - Wine's Tahoma, Marlett, Wingdings and Symbol;
#  - Metric-compatible fontconfig aliases (deploy/fonts-local.conf) + optional /data/fonts mount.
COPY deploy/fonts-local.conf /etc/fonts/local.conf
RUN sed -i 's/^Components: main$/Components: main contrib/' /etc/apt/sources.list.d/debian.sources \
    && echo "ttf-mscorefonts-installer msttcorefonts/accepted-mscorefonts-eula select true" | debconf-set-selections \
    && apt-get update && apt-get install -y --no-install-recommends \
      fontconfig \
      ttf-mscorefonts-installer \
      fonts-crosextra-carlito \
      fonts-crosextra-caladea \
      fonts-wine \
    && for f in Verdana Georgia Trebuchet_MS Comic_Sans_MS Impact Arial_Black Webdings; do \
         test -s "/usr/share/fonts/truetype/msttcorefonts/$f.ttf" || { echo "missing core font $f" >&2; exit 1; }; \
       done \
    && mkdir -p /usr/share/fonts/truetype/wine /usr/local/share/fonts/windows \
    && for f in tahoma tahomabd marlett wingding symbol; do \
         ln -sf "/usr/share/wine/fonts/$f.ttf" /usr/share/fonts/truetype/wine/; \
       done \
    && fc-cache -f \
    && fc-list : family | grep -qx Tahoma \
    && rm -rf /var/lib/apt/lists/*

# Optional local self-build prefetch of Camoufox (stealth Firefox kernel) + its bundled Windows
# font groups (LMW/LW/MW/W), shared into /usr/local/share/fonts/windows so BOTH CloakBrowser and
# Camoufox expose rich Windows font metrics without pushing any public container image.
ARG TARGETARCH
ARG PREFETCH_CAMOUFOX=false
ARG CAMOUFOX_TAG=v159.0-beta.43
RUN if [ "$PREFETCH_CAMOUFOX" = "true" ]; then \
      set -eux; \
      ver="${CAMOUFOX_TAG#v}"; \
      case "${TARGETARCH}" in \
        amd64) asset="camoufox-${ver}-lin.x86_64.zip"; sha="9315ff337b730b697a17298b37575945036a2607b888759e900bc31f7f910cb2" ;; \
        arm64) asset="camoufox-${ver}-lin.arm64.zip";  sha="4b57cba5ae88388c2440200daf2257be240cf1eac2c2b3adff1e2ecda1900c16" ;; \
        *) echo "unsupported arch for camoufox: ${TARGETARCH}" >&2; exit 1 ;; \
      esac; \
      url="https://github.com/daijro/camoufox/releases/download/${CAMOUFOX_TAG}/${asset}"; \
      curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 --max-time 600 -o /tmp/camoufox.zip "$url"; \
      echo "${sha}  /tmp/camoufox.zip" | sha256sum -c -; \
      mkdir -p /opt/camoufox; \
      unzip -q /tmp/camoufox.zip -d /opt/camoufox; \
      rm -f /tmp/camoufox.zip; \
      chmod -R a+rX /opt/camoufox; \
      chmod 0755 /opt/camoufox/camoufox-bin; \
      mkdir -p /usr/local/share/fonts/windows; \
      for grp in LMW LW MW W; do \
        if [ -d "/opt/camoufox/fonts/${grp}" ]; then \
          ln -sfn "/opt/camoufox/fonts/${grp}" "/usr/local/share/fonts/windows/${grp}"; \
        fi; \
      done; \
      fc-cache -f; \
    fi

ENV SELFHOST_PW_FIREFOX_DRIVER_DIR=/opt/pw-firefox-driver
COPY --from=pwfirefox /opt/pw-firefox-driver /opt/pw-firefox-driver
COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN groupadd -g 1000 appuser \
    && useradd -m -u 1000 -g 1000 -s /bin/bash appuser \
    && chmod +x /usr/local/bin/docker-entrypoint.sh \
    && mkdir -p /data /data/bin /tmp/.X11-unix \
    && chmod 1777 /tmp/.X11-unix \
    && chmod -R a+rX /ms-playwright /opt/pw-driver /opt/pw-firefox-driver \
    && chown -R appuser:appuser /data

USER appuser
ENV HOME=/home/appuser
WORKDIR /data

VOLUME ["/data"]
EXPOSE 8098

HEALTHCHECK --interval=30s --timeout=6s --start-period=25s --retries=3 \
  CMD sh -c 'PORT="${SELFHOST_LISTEN##*:}"; curl -fsS "http://127.0.0.1:${PORT:-8098}/healthz" >/dev/null' || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]
