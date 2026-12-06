# syntax=docker/dockerfile:1

# Stage 1: Build the Vue 3 + Naive UI single-page panel
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Stage 2: Runtime with Python 3.12, Patchright Chromium, Xvfb + x11vnc + noVNC
FROM python:3.12-slim-bookworm AS runtime

ARG VERSION=dev
LABEL org.opencontainers.image.title="oci-signup-helper" \
      org.opencontainers.image.description="Self-hosted multi-session OCI signup & form automation panel with Vue 3 SPA, noVNC live view, and OpenAI/Anthropic Vision hCaptcha solver" \
      org.opencontainers.image.source="https://github.com/genguzzz/oci-signup-helper" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.licenses="MIT"

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
    SELFHOST_LISTEN=0.0.0.0:8098 \
    SELFHOST_ALLOW_NON_LOCAL=true \
    SELFHOST_DATA_DIR=/data \
    SELFHOST_NOVNC_EMBEDDED=true \
    SELFHOST_NOVNC_URL=http://127.0.0.1:6080/vnc.html \
    SELFHOST_NOVNC_DISPLAY=:99 \
    SELFHOST_BROWSER_HEADLESS=false

# Base runtime tools + virtual display + noVNC stack + fonts
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      curl \
      tini \
      xvfb \
      x11vnc \
      novnc \
      websockify \
      fluxbox \
      x11-xserver-utils \
      fonts-liberation \
      fonts-noto-color-emoji \
      fonts-noto-cjk \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY requirements.txt ./
RUN pip install --no-cache-dir -r requirements.txt \
    && patchright install-deps chromium \
    && patchright install chromium \
    && rm -rf /var/lib/apt/lists/* /root/.cache/pip

COPY selfhost_helper/ ./selfhost_helper/
COPY tools/live_debug.py tools/cards_vault.py tools/create_task.py ./tools/
COPY --from=web-builder /src/web/dist ./web/dist
COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN groupadd -g 1000 appuser \
    && useradd -m -u 1000 -g 1000 -s /bin/bash appuser \
    && chmod +x /usr/local/bin/docker-entrypoint.sh \
    && mkdir -p /data /tmp/.X11-unix \
    && chmod 1777 /tmp/.X11-unix \
    && chmod -R a+rX /ms-playwright \
    && chown -R appuser:appuser /app /data

USER appuser
ENV HOME=/home/appuser

VOLUME ["/data"]
EXPOSE 8098

HEALTHCHECK --interval=30s --timeout=6s --start-period=15s --retries=3 \
  CMD sh -c 'PORT="${SELFHOST_LISTEN##*:}"; curl -fsS "http://127.0.0.1:${PORT:-8098}/healthz" >/dev/null' || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]
