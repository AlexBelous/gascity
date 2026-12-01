#!/usr/bin/env python3
"""Run both parts of the fork's macOS lint B without losing formatter errors."""
import os
import pathlib
import re
import subprocess
import sys
import tempfile

root = pathlib.Path(__file__).resolve().parents[3]
config = root / ".golangci.yml"
source = config.read_text(encoding="utf-8")
def section(text, name):
    matches = list(re.finditer(r"(?m)^" + name + r":\s*(?:#.*)?$", text))
    if len(matches) != 1:
        sys.exit("ambiguous " + name + " section; refusing to split")
    start = matches[0].end()
    end_match = re.search(r"(?m)^[^\s#][^\n]*:", text[start:])
    end = start + end_match.start() if end_match else len(text)
    return start, end


def selector(text, name, expected=None):
    start, end = section(text, name)
    body = text[start:end]
    headers = list(re.finditer(r"(?m)^  enable:[ \t]*(?:#.*)?$", body))
    if len(headers) != 1:
        sys.exit("ambiguous " + name + " selector; refusing to split")
    match = headers[0]
    tail = body[match.end():]
    boundary = re.search(r"(?m)^  [^ \t#\n]", tail)
    stop = boundary.start() if boundary else len(tail)
    entries = tail[:stop]
    values = []
    for line in entries.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        item = re.fullmatch(r"    - ([a-z0-9_-]+)[ \t]*(?:#.*)?", line)
        if not item:
            sys.exit("unsupported " + name + " selector; refusing to split")
        values.append(item.group(1))
    if not values or len(set(values)) != len(values) or (expected is not None and set(values) != set(expected)):
        sys.exit("unexpected " + name + " selector; refusing to split")
    if name == "linters" and re.search(r"(?m)^  default:", body):
        sys.exit("unexpected linters default; refusing to split")
    return start + match.start(), start + match.end() + stop


def replace_selector(text, name, expected, replacement):
    start, end = selector(text, name, expected)
    return text[:start] + replacement + text[end:]


formatters = ["gofumpt", "goimports"]
selector(source, "linters")
rest = replace_selector(source, "formatters", formatters, "  enable:\n    - gofumpt\n")
single = replace_selector(source, "formatters", formatters, "  enable:\n    - goimports\n")
single = replace_selector(single, "linters", None, "  default: none\n  enable:\n    - errcheck\n")
paths = []
try:
    for name, contents in (("rest", rest), ("goimports", single)):
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=root,
                                         prefix=".golangci-mac-" + name + "-",
                                         suffix=".yml", delete=False) as f:
            paths.append(pathlib.Path(f.name))
            f.write(contents)
    results = []
    for name, path in zip(("rest", "goimports"), paths):
        env = os.environ.copy()
        env["LINT_FLAGS"] = env.get("LINT_FLAGS", "") + (" --disable=errcheck" if name == "rest" else "") + " --config=" + path.name
        print("Running fork lint B: " + name, flush=True)
        result = subprocess.run(["make", "lint-golangci"], cwd=root, env=env, check=False)
        results.append(result.returncode)
        print("Fork lint B " + name + " exit: " + str(result.returncode), flush=True)
    first_failure = next((code for code in results if code != 0), 0)
    sys.exit(128 - first_failure if first_failure < 0 else first_failure)
finally:
    for path in paths:
        path.unlink(missing_ok=True)
