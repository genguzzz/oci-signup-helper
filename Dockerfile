# syntax=docker/dockerfile:1
# oci-signup-helper runtime image (modeled on genguzzz/sbpanel).
# It holds NO application code: only the Chromium + Xvnc (TigerVNC, falls back to Xvfb + x11vnc) + noVNC runtime base.
# On container start, the entrypoint downloads the release binary specified by SELFHOST_VERSION
# (default: latest), verifies it against checksums.txt, caches it in /data/bin, and runs it.
# Restarting the container picks up newer releases without rebuilding the Docker image.
# Set SELFHOST_VERSION=vX.Y.Z to pin a release, or SELFHOST_MIRROR=https://... for a mirror.

FROM python:3.12-slim-bookworm AS runtime

# sing-box kernel for the panel's proxy pool (subscriptions → one loopback inbound per node).
ARG SINGBOX_VERSION=1.14.8
ARG TARGETARCH

LABEL org.opencontainers.image.title="oci-signup-helper" \
      org.opencontainers.image.description="Runtime image for oci-signup-helper (Chromium + noVNC): auto-downloads and runs the latest verified release binary" \
      org.opencontainers.image.source="https://github.com/genguzzz/oci-signup-helper" \
      org.opencontainers.image.licenses="MIT"

ENV DEBIAN_FRONTEND=noninteractive \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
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

# Runtime tools + virtual display + noVNC stack + fonts + Chromium browser binaries
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      tar \
      tini \
      xvfb \
      x11vnc \
      tigervnc-standalone-server \
      novnc \
      websockify \
      fluxbox \
      x11-xserver-utils \
      fonts-liberation \
      fonts-noto-color-emoji \
      fonts-noto-cjk \
    && pip install --no-cache-dir "patchright>=1.52.0" \
    && patchright install-deps chromium \
    && patchright install --no-shell chromium \
    && CHROME_BIN="$(find /ms-playwright -maxdepth 4 -type f -name chrome | head -n 1)" \
    && test -n "$CHROME_BIN" \
    && ln -sf "$CHROME_BIN" /usr/local/bin/chromium \
    && pip uninstall -y patchright \
    && rm -rf /var/lib/apt/lists/* /root/.cache/pip

RUN set -eux; \
    arch="${TARGETARCH:-$(dpkg --print-architecture)}"; \
    case "$arch" in amd64|arm64) ;; *) echo "unsupported arch: $arch" >&2; exit 1 ;; esac; \
    name="sing-box-${SINGBOX_VERSION}-linux-${arch}"; \
    base="https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}"; \
    curl -fsSL --retry 3 -o /tmp/sb.tar.gz "${base}/${name}.tar.gz"; \
    tar -xzf /tmp/sb.tar.gz -C /tmp; \
    install -m 0755 "/tmp/${name}/sing-box" /usr/local/bin/sing-box; \
    rm -rf /tmp/sb.tar.gz "/tmp/${name}"; \
    sing-box version

COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN groupadd -g 1000 appuser \
    && useradd -m -u 1000 -g 1000 -s /bin/bash appuser \
    && chmod +x /usr/local/bin/docker-entrypoint.sh \
    && mkdir -p /data /data/bin /tmp/.X11-unix \
    && chmod 1777 /tmp/.X11-unix \
    && chmod -R a+rX /ms-playwright \
    && chown -R appuser:appuser /data

USER appuser
ENV HOME=/home/appuser
WORKDIR /data

VOLUME ["/data"]
EXPOSE 8098

HEALTHCHECK --interval=30s --timeout=6s --start-period=25s --retries=3 \
  CMD sh -c 'PORT="${SELFHOST_LISTEN##*:}"; curl -fsS "http://127.0.0.1:${PORT:-8098}/healthz" >/dev/null' || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]
