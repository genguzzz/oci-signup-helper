"""AES-256-GCM encrypted storage for tasks, proxy presets, and payment card vault.

Design guarantees:
- Data directory is created with mode 0700; all encrypted files are mode 0600.
- Encryption key is derived from the server secret + per-installation random salt
  using scrypt.
- Secure purge overwrites encrypted files with zeros before unlinking.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import threading
from pathlib import Path
from typing import Any

from cryptography.hazmat.primitives.ciphers.aead import AESGCM

SAFE_NAME_RE = re.compile(r"^[a-z0-9_-]{1,32}$")


def _secure_delete(path: Path) -> bool:
    """Overwrite file bytes with zeros, fsync, and unlink. Returns True if removed."""
    if not path.exists():
        return False
    try:
        size = path.stat().st_size
        if size > 0:
            with open(path, "r+b") as fh:
                fh.write(b"\x00" * size)
                fh.flush()
                os.fsync(fh.fileno())
    except OSError:
        pass
    try:
        path.unlink()
        return True
    except FileNotFoundError:
        return False


def _write_mode_600(path: Path, data: bytes) -> None:
    tmp = path.with_suffix(path.suffix + ".tmp")
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, data)
        os.fsync(fd)
    finally:
        os.close(fd)
    os.replace(tmp, path)
    os.chmod(path, 0o600)


class EncryptedStateStore:
    """Manages AES-256-GCM encrypted collections and HMAC session signing secret."""

    VERSION = b"OSA2"  # 4-byte format header

    def __init__(self, data_dir: Path, master_secret: str) -> None:
        self.data_dir = data_dir
        self.state_path = data_dir / "tasks.state.enc"
        self.salt_path = data_dir / "state.salt"
        self.auth_secret_path = data_dir / "session.key"
        self._lock = threading.RLock()

        os.makedirs(self.data_dir, mode=0o700, exist_ok=True)
        os.chmod(self.data_dir, 0o700)

        salt = self._load_or_create_bytes(self.salt_path, 32)
        key = hashlib.scrypt(
            master_secret.encode("utf-8"),
            salt=salt,
            n=2**14,
            r=8,
            p=1,
            dklen=32,
        )
        self._aead = AESGCM(key)
        self.session_secret = self._load_or_create_bytes(self.auth_secret_path, 32)

    def _load_or_create_bytes(self, path: Path, size: int) -> bytes:
        if path.exists():
            raw = path.read_bytes()
            if len(raw) == size:
                os.chmod(path, 0o600)
                return raw
        val = secrets.token_bytes(size)
        _write_mode_600(path, val)
        return val

    def _path_for(self, name: str) -> Path:
        if not SAFE_NAME_RE.match(name):
            raise ValueError(f"invalid store name: {name!r}")
        return self.data_dir / f"{name}.enc"

    def save_named(self, name: str, state: Any) -> None:
        path = self._path_for(name)
        aad = self.VERSION + name.encode("ascii")
        with self._lock:
            plaintext = json.dumps(state, separators=(",", ":"), ensure_ascii=False).encode("utf-8")
            nonce = secrets.token_bytes(12)
            ciphertext = self._aead.encrypt(nonce, plaintext, aad)
            _write_mode_600(path, self.VERSION + nonce + ciphertext)

    def load_named(self, name: str) -> Any | None:
        path = self._path_for(name)
        aad = self.VERSION + name.encode("ascii")
        with self._lock:
            if not path.exists():
                return None
            raw = path.read_bytes()
            if len(raw) < 4 + 12 + 16 or raw[:4] != self.VERSION:
                return None
            nonce = raw[4:16]
            ciphertext = raw[16:]
            try:
                plaintext = self._aead.decrypt(nonce, ciphertext, aad)
                return json.loads(plaintext.decode("utf-8"))
            except Exception:
                return None

    def purge_named(self, name: str) -> bool:
        path = self._path_for(name)
        with self._lock:
            return _secure_delete(path)

    def has_named(self, name: str) -> bool:
        return self._path_for(name).exists()

    # Convenience aliases for default task store
    def save(self, state: dict[str, Any]) -> None:
        self.save_named("tasks", state)

    def load(self) -> dict[str, Any] | None:
        data = self.load_named("tasks")
        return data if isinstance(data, dict) else None

    def purge(self) -> bool:
        return self.purge_named("tasks")

    def has_persisted_state(self) -> bool:
        return self.has_named("tasks")

    def seal(self, aad: bytes, plaintext: bytes) -> bytes:
        """AES-256-GCM seal. Layout: b'C1' || nonce(12) || ciphertext+tag."""
        nonce = secrets.token_bytes(12)
        with self._lock:
            ciphertext = self._aead.encrypt(nonce, plaintext, aad)
        return b"C1" + nonce + ciphertext

    def open_sealed(self, aad: bytes, blob: bytes) -> bytes:
        """Decrypt a blob produced by seal(). Raises ValueError on tamper or wrong key."""
        if len(blob) < 2 + 12 + 16 or blob[:2] != b"C1":
            raise ValueError("sealed blob is corrupt")
        nonce = blob[2:14]
        ciphertext = blob[14:]
        try:
            with self._lock:
                return self._aead.decrypt(nonce, ciphertext, aad)
        except Exception as exc:
            raise ValueError("sealed blob failed to decrypt") from exc


def secure_delete_file(path: Path) -> bool:
    """Public helper for securely deleting a local file."""
    return _secure_delete(path)
