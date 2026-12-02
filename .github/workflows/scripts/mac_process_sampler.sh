#!/usr/bin/env bash
# Sourced by a CI step; empty/default flag leaves the existing command alone.
mac_process_sampler_start() {
  if [ "${MAC_PROCESS_DIAGNOSTICS:-}" != 1 ]; then return 0; fi
  python3 .github/workflows/scripts/mac_process_sampler.py "$$" &
  mac_process_sampler_pid=$!
  trap mac_process_sampler_stop EXIT
}
mac_process_sampler_stop() {
  if [ -n "${mac_process_sampler_pid:-}" ]; then
    kill "$mac_process_sampler_pid" 2>/dev/null || :
    wait "$mac_process_sampler_pid" 2>/dev/null || :
    mac_process_sampler_pid=
  fi
}
