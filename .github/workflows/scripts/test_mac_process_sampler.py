import importlib.util
import os
import pathlib
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).parent
spec = importlib.util.spec_from_file_location("sampler", HERE / "mac_process_sampler.py")
sampler = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sampler)


class SamplerTest(unittest.TestCase):
    def test_descendants_fixed_categories_and_exclusion(self):
        snapshot = "\n".join((
            "100 1 /bin/bash", "101 100 /usr/bin/go", "102 101 /private/tool/compile",
            "103 101 /private/tool/link", "104 100 /private/gc.test", "105 100 /private/golangci-lint",
            "106 100 /private/other", "110 100 /private/python", "111 110 /bin/ps",
            "200 1 /usr/bin/go", "201 200 /private/tool/compile",
        ))
        self.assertEqual(sampler.count_processes(snapshot, 100, 110), {
            "go": 1, "compile": 1, "link": 1, "test": 1, "linter": 1, "unknown": 1,
        })
        with self.assertRaises(ValueError):
            sampler.count_processes(snapshot, 999, 110)
        with self.assertRaises(ValueError):
            sampler.count_processes("not a valid row", 100, 110)

    def test_shell_disabled_and_exit_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = pathlib.Path(tmp) / "python3"
            fake.write_text('#!/bin/sh\nprintf "started\\n" > "$SAMPLER_FIXTURE"\ntrap "exit 0" TERM\nwhile :; do sleep 0.1; done\n')
            fake.chmod(0o755)
            fixture = pathlib.Path(tmp) / "started"
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], SAMPLER_FIXTURE=str(fixture))
            script = 'source .github/workflows/scripts/mac_process_sampler.sh; mac_process_sampler_start; exit 7'
            result = subprocess.run(["bash", "-c", script], cwd=HERE.resolve().parents[2], env=dict(env, MAC_PROCESS_DIAGNOSTICS=""), capture_output=True, timeout=5)
            self.assertEqual(result.returncode, 7)
            self.assertFalse(fixture.exists())
            script = 'source .github/workflows/scripts/mac_process_sampler.sh; mac_process_sampler_start; while [ ! -f "$SAMPLER_FIXTURE" ]; do sleep 0.01; done; exit 7'
            result = subprocess.run(["bash", "-c", script], cwd=HERE.resolve().parents[2], env=dict(env, MAC_PROCESS_DIAGNOSTICS="1"), capture_output=True, timeout=5)
            self.assertEqual(result.returncode, 7)
            self.assertTrue(fixture.exists())


if __name__ == "__main__":
    unittest.main()
