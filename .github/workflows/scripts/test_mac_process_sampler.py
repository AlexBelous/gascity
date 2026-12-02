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
    def test_resource_aggregation_and_privacy(self):
        snapshot = "\n".join((
            "100 1 100 0.1 /bin/bash", "101 100 1024 12.5 /usr/bin/go",
            "102 101 2048 25.0 /private/tool/compile", "103 101 64 1.5 /private/tool/compile",
            "104 100 500 3.0 /private/secret-name", "110 100 100 1.0 /private/python",
            "111 110 999 99.0 /private/sampler-child", "200 1 8000 80.0 /private/unrelated",
        ))
        totals = sampler.sample_processes(snapshot, 100, 110)
        self.assertEqual(totals["go"], [1, 1024, 12.5])
        self.assertEqual(totals["compile"], [2, 2112, 26.5])
        self.assertEqual(totals["unknown"], [1, 500, 3.0])
        rendered = sampler.format_sample(totals)
        self.assertIn("compile=2 compile_rss_kib=2112 compile_cpu_pct=26.5", rendered)
        for private in ("/private", "secret-name", "sampler-child", "unrelated", "8000", "99.0"):
            self.assertNotIn(private, rendered)

    def test_resource_snapshot_fails_closed(self):
        root = "100 1 1 0.0 /bin/bash\n110 100 1 0.0 /bin/python\n"
        for bad in ("101 100 ? 1.0 /bin/go", "101 100 1 NaN /bin/go", "101 100 1 inf /bin/go", "101 100 1 -1 /bin/go", "101 100 1", "100 1 1 0 /duplicate"):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                sampler.sample_processes(root + bad, 100, 110)
            self.assertEqual(sampler.format_snapshot(root + bad, 100, 110), "unavailable")
        for missing_root, missing_sampler in ((999, 110), (100, 999)):
            with self.assertRaises(ValueError):
                sampler.sample_processes(root, missing_root, missing_sampler)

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
            fake.write_text('#!/bin/sh\nprintf "started\\n" > "$SAMPLER_FIXTURE"\ntrap \'printf "stopped\\n" > "$SAMPLER_STOPPED"; exit 0\' TERM\nwhile :; do sleep 0.1; done\n')
            fake.chmod(0o755)
            fixture = pathlib.Path(tmp) / "started"
            stopped = pathlib.Path(tmp) / "stopped"
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], SAMPLER_FIXTURE=str(fixture), SAMPLER_STOPPED=str(stopped))
            script = 'source .github/workflows/scripts/mac_process_sampler.sh; mac_process_sampler_start; exit 7'
            result = subprocess.run(["bash", "-c", script], cwd=HERE.resolve().parents[2], env=dict(env, MAC_PROCESS_DIAGNOSTICS=""), capture_output=True, timeout=5)
            self.assertEqual(result.returncode, 7)
            self.assertFalse(fixture.exists())
            script = 'source .github/workflows/scripts/mac_process_sampler.sh; mac_process_sampler_start; while [ ! -f "$SAMPLER_FIXTURE" ]; do sleep 0.01; done; exit 7'
            result = subprocess.run(["bash", "-c", script], cwd=HERE.resolve().parents[2], env=dict(env, MAC_PROCESS_DIAGNOSTICS="1"), capture_output=True, timeout=5)
            self.assertEqual(result.returncode, 7)
            self.assertTrue(fixture.exists())
            self.assertTrue(stopped.exists())


if __name__ == "__main__":
    unittest.main()
