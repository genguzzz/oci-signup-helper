"""WebSocket <-> unix-socket VNC bridge for per-session displays.

The panel terminates the browser's WebSocket itself and relays RFB bytes to the
session's x11vnc unix socket. There is no websockify process and no VNC TCP
port, so the live view is reachable only through the authenticated panel.

Only what noVNC needs is implemented: binary frames, ping/pong, close, and
continuation frames (relayed as part of the byte stream).
"""

from __future__ import annotations

import base64
import hashlib
import select
import socket
import struct
import threading
import time
from typing import BinaryIO, Callable

WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
MAX_CLIENT_FRAME = 1 << 20
READ_CHUNK = 65536
POLL_SECONDS = 2.0
PING_SECONDS = 30.0
# The browser answers our pings, so a viewer that sends nothing for this long is gone.
CLIENT_IDLE_SECONDS = 75.0
OP_CONT, OP_TEXT, OP_BINARY, OP_CLOSE, OP_PING, OP_PONG = 0x0, 0x1, 0x2, 0x8, 0x9, 0xA
RFB_KEY_EVENT = 4
RFB_POINTER_EVENT = 5


def accept_key(client_key: str) -> str:
    return base64.b64encode(hashlib.sha1((client_key + WS_GUID).encode("ascii"), usedforsecurity=False).digest()).decode("ascii")


def encode_frame(opcode: int, payload: bytes) -> bytes:
    """A final, unmasked server frame."""
    n = len(payload)
    if n < 126:
        head = struct.pack("!BB", 0x80 | opcode, n)
    elif n < 1 << 16:
        head = struct.pack("!BBH", 0x80 | opcode, 126, n)
    else:
        head = struct.pack("!BBQ", 0x80 | opcode, 127, n)
    return head + payload


def _unmask(mask: bytes, data: bytes) -> bytes:
    if not data:
        return data
    reps = len(data) // 4 + 1
    key = int.from_bytes((mask * reps)[: len(data)], "big")
    return (int.from_bytes(data, "big") ^ key).to_bytes(len(data), "big")


class _Closed(Exception):
    pass


def _read_exact(reader: BinaryIO, n: int) -> bytes:
    data = reader.read(n) if n else b""
    if len(data) < n:
        raise _Closed()
    return data


def read_frame(reader: BinaryIO) -> tuple[int, bytes]:
    """Read one client frame; raises _Closed on EOF or a protocol violation."""
    b0, b1 = _read_exact(reader, 2)
    opcode = b0 & 0x0F
    length = b1 & 0x7F
    if not b1 & 0x80:
        raise _Closed()  # clients must mask
    if length == 126:
        length = struct.unpack("!H", _read_exact(reader, 2))[0]
    elif length == 127:
        length = struct.unpack("!Q", _read_exact(reader, 8))[0]
    if length > MAX_CLIENT_FRAME:
        raise _Closed()
    mask = _read_exact(reader, 4)
    return opcode, _unmask(mask, _read_exact(reader, length))


def relay(
    client: socket.socket,
    reader: BinaryIO,
    vnc: socket.socket,
    *,
    on_input: Callable[[], None],
    stopping: threading.Event,
) -> None:
    """Pump bytes both ways until either side closes. The 101 response must already be sent."""
    send_lock = threading.Lock()
    done = threading.Event()

    def send(opcode: int, payload: bytes) -> None:
        with send_lock:
            client.sendall(encode_frame(opcode, payload))

    def downstream() -> None:
        last_ping = time.monotonic()
        try:
            while not done.is_set() and not stopping.is_set():
                ready, _, _ = select.select([vnc], [], [], POLL_SECONDS)
                if not ready:
                    if time.monotonic() - last_ping >= PING_SECONDS:
                        send(OP_PING, b"")
                        last_ping = time.monotonic()
                    continue
                data = vnc.recv(READ_CHUNK)
                if not data:
                    break
                send(OP_BINARY, data)
        except OSError:
            pass
        finally:
            done.set()
            try:
                send(OP_CLOSE, struct.pack("!H", 1000))
            except OSError:
                pass
            try:
                client.shutdown(socket.SHUT_RDWR)  # unblocks the upstream reader
            except OSError:
                pass

    client.settimeout(CLIENT_IDLE_SECONDS)
    t = threading.Thread(target=downstream, name="vnc-down", daemon=True)
    t.start()
    try:
        while not done.is_set():
            opcode, payload = read_frame(reader)
            if opcode in (OP_BINARY, OP_TEXT, OP_CONT):
                if payload and payload[0] in (RFB_KEY_EVENT, RFB_POINTER_EVENT):
                    on_input()
                vnc.sendall(payload)
            elif opcode == OP_PING:
                send(OP_PONG, payload)
            elif opcode == OP_CLOSE:
                break
    except (_Closed, OSError, ValueError):
        pass
    finally:
        done.set()
        try:
            vnc.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        t.join(timeout=POLL_SECONDS + 1)
