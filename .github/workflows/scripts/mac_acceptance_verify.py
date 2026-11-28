#!/usr/bin/env python3
"""Verify streamed go test JSON accounts for every planned top-level test."""
from collections import deque
import json
import sys

ROOT = "github.com/gastownhall/gascity/test/acceptance"


def verify(lines, expected):
    want = set(expected)
    if not want or len(want) != len(expected):
        raise ValueError("empty or duplicate expected selection")
    started = set()
    finished = {}
    package_pass = False
    tail = deque(maxlen=80)
    try:
        for line in lines:
            event = json.loads(line)
            if event.get("Package") != ROOT:
                raise ValueError("wrong or missing package: " + repr(event.get("Package")))
            action, name = event.get("Action"), event.get("Test", "")
            if action in ("output", "fail", "skip"):
                tail.append("{} {} {}".format(action, name or "<package>", event.get("Output", "").rstrip()[:1000]))
            if not name and action == "pass":
                package_pass = True
            if "/" in name or not name:
                continue
            if action == "run":
                if name not in want or name in started:
                    raise ValueError("unexpected or duplicate test start: " + name)
                started.add(name)
            if action in ("pass", "skip", "fail"):
                if name not in started or name in finished:
                    raise ValueError("unexpected or duplicate test result: " + name)
                finished[name] = action
        if started != want or set(finished) != want or not package_pass:
            raise ValueError("missing test start/result or successful package completion")
        if "fail" in finished.values():
            raise ValueError("test failure: " + ", ".join(sorted(k for k, v in finished.items() if v == "fail")))
        skipped = sorted(name for name, result in finished.items() if result == "skip")
        if len(skipped) == len(want):
            raise ValueError("all selected tests skipped: " + ", ".join(skipped))
        return skipped
    except (ValueError, KeyError) as exc:
        raise ValueError("{}\nLast test events (up to 80, 1000 chars each):\n{}".format(exc, "\n".join(tail))) from exc


if __name__ == "__main__":
    try:
        skipped = verify(sys.stdin, sys.argv[1].split(","))
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        raise SystemExit(1) from exc
    print("Verified expected tests; skipped:", ", ".join(skipped) or "none")
