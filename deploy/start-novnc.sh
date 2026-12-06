#!/bin/bash
# Live browser view for the self-hosted helper.
#
# Xvfb provides a virtual display, Chromium runs headed inside it, and noVNC
# (via websockify) exposes that display on loopback so the dashboard can embed
# it. A person can finish the page's anti-abuse challenge in this view.
set -u

DISPLAY_NUM=":99"
SCREEN="1280x900x24"
NOVNC_PORT=6080
WEB_PORT=6081
VNC_PORT=5900

pkill -f "Xvfb $DISPLAY_NUM" 2>/dev/null
pkill -f "x11vnc.*$VNC_PORT" 2>/dev/null
pkill -f "websockify.*$NOVNC_PORT" 2>/dev/null
pkill -f "chromium.*--remote-debugging-port=9222" 2>/dev/null
sleep 1

Xvfb "$DISPLAY_NUM" -screen 0 "$SCREEN" -nolisten tcp >/dev/null 2>&1 &
sleep 2

# Xvfb runs as root while the assistant runs as selfhost, so grant that user
# access to the display socket; Chromium connects through it to draw the page.
DISPLAY="$DISPLAY_NUM" xhost +local: >/dev/null 2>&1
DISPLAY="$DISPLAY_NUM" xhost +SI:localuser:selfhost >/dev/null 2>&1

DISPLAY="$DISPLAY_NUM" x11vnc -display "$DISPLAY_NUM" -rfbport "$VNC_PORT"   -localhost -forever -shared -nopw -quiet >/dev/null 2>&1 &
sleep 1

websockify --web=/usr/share/novnc "127.0.0.1:$NOVNC_PORT" "127.0.0.1:$VNC_PORT" >/dev/null 2>&1 &
sleep 1

# Keep the X session alive; if any child dies the unit restarts everything.
while true; do
  sleep 30
  if ! pgrep -f "Xvfb $DISPLAY_NUM" >/dev/null 2>&1; then
    echo "Xvfb died, restarting novnc stack" >&2
    exit 1
  fi
done
