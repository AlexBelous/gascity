#!/usr/bin/env bash
# Small inputs must not repeatedly initialize the formatters' import indexes.
set -euo pipefail

checker="$PWD/${1:?checker path required}"
fixture="${TEST_TMPDIR:?}/format-fixture"
export FORMAT_COUNTS="$TEST_TMPDIR/formatter-counts"
mkdir -p "$fixture" "$FORMAT_COUNTS"

cat > "$TEST_TMPDIR/formatter" <<'FORMATTER'
#!/usr/bin/env bash
set -euo pipefail
tool=${0##*/}
mode=$1
shift
if [[ $mode == -d ]]; then exit 0; fi
[[ $mode == -l ]] || exit 80
printf '%s\n' "$#" >> "$FORMAT_COUNTS/$tool"
[[ ${FORMAT_FAIL_TOOL-} != "$tool" ]] || exit 2
for path do
	case "$path" in
		*/vendor/*|*/testdata/*|*/.hidden/*|*/_hidden/*|*/generated.go) exit 81 ;;
	esac
	if [[ ${FORMAT_UNFORMATTED-} == "$path" ]]; then printf '%s\n' "$path"; fi
done
FORMATTER
chmod +x "$TEST_TMPDIR/formatter"
cp "$TEST_TMPDIR/formatter" "$TEST_TMPDIR/gofumpt"
cp "$TEST_TMPDIR/formatter" "$TEST_TMPDIR/goimports"

for i in $(seq 1 130); do
	printf 'package check\n' > "$fixture/file_$i.go"
done
printf 'package check\n' > "$fixture/name with space.go"
for directory in vendor testdata .hidden _hidden; do
	mkdir -p "$fixture/$directory"
	printf 'package ignored\n' > "$fixture/$directory/skip.go"
done
printf '// Code generated fixture DO NOT EDIT.\npackage ignored\n' > "$fixture/generated.go"

run_checker() {
	(cd "$fixture" && "$checker" "$TEST_TMPDIR/gofumpt" "$TEST_TMPDIR/goimports")
}

run_checker > "$TEST_TMPDIR/check-output" 2>&1
for tool in gofumpt goimports; do
	invocations=$(wc -l < "$FORMAT_COUNTS/$tool" | tr -d ' ')
	inputs=$(awk '{ total += $1 } END { print total }' "$FORMAT_COUNTS/$tool")
	if [[ $invocations -gt 2 ]]; then
		echo "$tool initialized $invocations times for only 131 short paths" >&2
		exit 1
	fi
	[[ $inputs == 131 ]] || { echo "$tool checked $inputs inputs, want 131" >&2; exit 1; }
done

export FORMAT_FAIL_TOOL=goimports
if run_checker > "$TEST_TMPDIR/failure-output" 2>&1; then
	echo 'formatter failure was accepted' >&2
	exit 1
fi
grep -F 'goimports failed' "$TEST_TMPDIR/failure-output" > /dev/null
unset FORMAT_FAIL_TOOL

export FORMAT_UNFORMATTED=./file_1.go
if run_checker > "$TEST_TMPDIR/unformatted-output" 2>&1; then
	echo 'unformatted input was accepted' >&2
	exit 1
fi
grep -F 'files goimports would change' "$TEST_TMPDIR/unformatted-output" > /dev/null
echo 'formatter batching, input coverage, exclusions and failure handling passed'
