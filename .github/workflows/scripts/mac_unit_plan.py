#!/usr/bin/env python3
"""Partition the real go list catalog without splitting packages."""
import json
import re
import sys

PREFIX = "github.com/gastownhall/gascity"
HEAVY = PREFIX + "/internal/workladder"


def plan(catalog):
    packages = catalog.splitlines()
    if not packages or len(packages) != len(set(packages)):
        raise ValueError("empty or duplicate package catalog")
    for package in packages:
        if not re.fullmatch(re.escape(PREFIX) + r"(?:/[A-Za-z0-9_.-]+)*", package):
            raise ValueError("invalid or external package")
        if any(part in (".", "..") for part in package.split("/")):
            raise ValueError("invalid package path component")
    if packages.count(PREFIX + "/cmd/gc") != 1:
        raise ValueError("cmd/gc missing from full catalog")
    selected = [p for p in packages if not p.endswith("/cmd/gc")]
    if selected.count(HEAVY) != 1 or len(selected) < 2:
        raise ValueError("workladder or remainder missing")
    rest = sorted(p for p in selected if p != HEAVY)
    return {
        "include": [
            {"label": "workladder", "packages": HEAVY},
            {"label": "other", "packages": " ".join(rest)},
        ]
    }


if __name__ == "__main__":
    with open(sys.argv[1], encoding="utf-8") as f:
        print(json.dumps(plan(f.read()), separators=(",", ":")))
