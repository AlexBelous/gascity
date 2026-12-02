#!/usr/bin/env python3
"""Build an exhaustive Mac acceptance matrix from one Go inventory."""
import json
import re
import sys

ROOT = "github.com/gastownhall/gascity/test/acceptance"
NAME = re.compile(r"(?:Test|Example|Fuzz)[A-Za-z0-9_]*\Z")


def plan(packages, listing, shards=4):
    packages = packages.splitlines()
    if not packages or len(packages) != len(set(packages)) or packages.count(ROOT) != 1:
        raise ValueError("invalid or duplicate acceptance package inventory")
    if any(not re.fullmatch(re.escape(ROOT) + r"(?:/[a-zA-Z0-9_]+)*", p) for p in packages):
        raise ValueError("package outside acceptance tree")
    lines = listing.splitlines()
    if not lines or not re.fullmatch(r"ok\s+" + re.escape(ROOT) + r"\s+\S+", lines[-1]):
        raise ValueError("missing final successful go test inventory record")
    candidates = lines[:-1]

    if any(not NAME.fullmatch(line) for line in candidates):
        raise ValueError("unrepresentable test inventory entry")
    names = candidates
    if len(names) < shards or len(names) != len(set(names)):
        raise ValueError("empty, insufficient or duplicate test inventory")
    names.sort()
    rows = []
    for i in range(shards):
        selected = names[i::shards]
        if not selected:
            raise ValueError("empty shard")
        # The value is passed through Make; $$ becomes the regex end anchor $.
        rows.append({"label": f"root-{i + 1}", "package": "./test/acceptance", "flags": "-count=1 -json -run '^({})$$'".format("|".join(selected)), "expected": ",".join(selected)})
    for p in sorted(packages):
        if p != ROOT:
            rows.append({"label": "pkg-" + p[len(ROOT) + 1:].replace("/", "-"), "package": "./test/acceptance" + p[len(ROOT):], "flags": "-count=1", "expected": ""})
    return {"include": rows}


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: mac_acceptance_plan.py PACKAGES LISTING")
    with open(sys.argv[1], encoding="utf-8") as f:
        packages = f.read()
    with open(sys.argv[2], encoding="utf-8") as f:
        listing = f.read()
    print(json.dumps(plan(packages, listing), separators=(",", ":")))
