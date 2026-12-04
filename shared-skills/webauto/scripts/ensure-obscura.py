#!/usr/bin/env python3
"""Install Webauto's latest official Obscura release and print its binary path."""

import hashlib
import json
import os
import platform
import re
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen

REPO = "h4ckf0r0day/obscura"
RELEASES = f"https://github.com/{REPO}/releases"
API = f"https://api.github.com/repos/{REPO}/releases/latest"
BINARIES = ("obscura", "obscura-worker")
TAG = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]*")


def release_from_page(asset_name):
    with urlopen(Request(f"{RELEASES}/latest", method="HEAD"), timeout=30) as response:
        tag = response.url.removeprefix(f"{RELEASES}/tag/")
    if not TAG.fullmatch(tag):
        raise ValueError("Could not resolve the official Obscura release tag")

    with urlopen(f"{RELEASES}/expanded_assets/{tag}", timeout=30) as response:
        assets = response.read().decode()
    asset_link = f'href="/{REPO}/releases/download/{tag}/{asset_name}"'
    row = next((item for item in assets.split("</li>") if asset_link in item), "")
    digest = re.search(r"sha256:[0-9a-f]{64}", row)
    return tag, digest.group() if digest else ""


def latest_release(asset_name):
    try:
        with urlopen(API, timeout=30) as response:
            release = json.load(response)
        tag = release.get("tag_name", "")
        asset = next((item for item in release["assets"] if item["name"] == asset_name), {})
        digest = asset.get("digest") or ""
    except HTTPError as error:
        if error.code not in (403, 429):
            raise
        tag, digest = release_from_page(asset_name)

    if not TAG.fullmatch(tag) or not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        raise ValueError(f"The latest release has no verifiable {asset_name} archive")
    return tag, digest.removeprefix("sha256:")


def installed(directory):
    return all(
        (directory / name).is_file() and os.access(directory / name, os.X_OK)
        for name in BINARIES
    )


def install_release(root, asset_name):
    tag, expected = latest_release(asset_name)
    destination = root / f"{tag}-{expected}"
    if installed(destination):
        return destination / "obscura"

    root.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=root) as temporary:
        archive = Path(temporary) / asset_name
        staging = Path(temporary) / "binaries"
        staging.mkdir()
        digest = hashlib.sha256()
        url = f"{RELEASES}/download/{tag}/{asset_name}"
        with urlopen(url, timeout=60) as response, archive.open("wb") as output:
            while chunk := response.read(1024 * 1024):
                digest.update(chunk)
                output.write(chunk)
        if digest.hexdigest() != expected:
            raise ValueError("Obscura archive SHA-256 mismatch")

        with tarfile.open(archive, "r:gz") as bundle:
            for member in bundle:
                name = Path(member.name).name
                if name in BINARIES and member.isfile():
                    target = staging / name
                    with bundle.extractfile(member) as source, target.open("xb") as output:
                        shutil.copyfileobj(source, output)
                    target.chmod(0o755)
        if not installed(staging):
            raise ValueError("Obscura archive is missing an executable")
        subprocess.run(
            [staging / "obscura", "--version"],
            check=True,
            stdout=subprocess.DEVNULL,
            timeout=15,
        )
        try:
            staging.rename(destination)
        except OSError:
            if not installed(destination):
                raise
    return destination / "obscura"


def main():
    system = {"Darwin": "macos", "Linux": "linux"}.get(platform.system())
    architecture = {"arm64": "aarch64", "aarch64": "aarch64", "x86_64": "x86_64"}
    arch = architecture.get(platform.machine())
    if not system or not arch:
        raise ValueError("Obscura setup supports macOS and Linux on arm64 and x86_64")

    data = Path(os.environ.get("XDG_DATA_HOME") or Path.home() / ".local/share")
    binary = install_release(data / "webauto" / "obscura", f"obscura-{arch}-{system}.tar.gz")
    print(binary)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, tarfile.TarError, subprocess.SubprocessError) as error:
        raise SystemExit(f"Obscura installation failed: {error}")
