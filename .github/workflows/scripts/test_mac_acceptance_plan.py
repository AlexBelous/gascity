import importlib.util
import json
import os
import pathlib
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).parent
spec = importlib.util.spec_from_file_location("plan", HERE / "mac_acceptance_plan.py")
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
spec = importlib.util.spec_from_file_location("verify", HERE / "mac_acceptance_verify.py")
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)


def listing(*names):
    return "\n".join((*names, "ok\t" + module.ROOT + "\t0.123s"))


class PlanTest(unittest.TestCase):
    def test_exhaustive_and_packages(self):
        packages = module.ROOT + "\n" + module.ROOT + "/helpers\n"
        names = ["TestAlpha", "TestBeta", "ExampleOne", "FuzzInput", "TestGamma"]
        rows = module.plan(packages, listing(*names))["include"]
        selected = []
        for row in rows[:4]:
            self.assertEqual(row["package"], "./test/acceptance")
            self.assertTrue(row["flags"].endswith(")$$'"))
            selected.extend(row["expected"].split(","))
        self.assertEqual(sorted(selected), sorted(names))
        self.assertEqual(rows[4]["package"], "./test/acceptance/helpers")
        self.assertEqual(rows[4]["flags"], "-count=1")

    def test_invalid_inventories_fail(self):
        good = listing("TestA", "TestB", "TestC", "TestD")
        for packages, entries in [(module.ROOT, "TestA\n"), (module.ROOT, listing("TestA", "TestB", "TestC", "TestD", "TestA")), (module.ROOT + "\n" + module.ROOT, good), (module.ROOT + "\noutside", good), (module.ROOT, "TestA\ntruncated")]:
            with self.assertRaises(ValueError):
                module.plan(packages, entries)

    def test_json_execution_evidence(self):
        events = [{"Action": "run", "Test": "TestA"}, {"Action": "skip", "Test": "TestA"}, {"Action": "run", "Test": "ExampleB"}, {"Action": "pass", "Test": "ExampleB"}, {"Action": "pass"}]
        lines = [json.dumps(dict(event, Package=module.ROOT)) for event in events]
        self.assertEqual(verify.verify(lines, ["TestA", "ExampleB"]), ["TestA"])
        for bad, expected in [(lines[:-1], ["TestA", "ExampleB"]), (lines, ["TestA", "ExampleB", "FuzzC"]), (lines, ["TestA"]), ([json.dumps({"Package": module.ROOT, "Action": "run", "Test": "TestA"}), json.dumps({"Package": module.ROOT, "Action": "fail", "Test": "TestA"}), json.dumps({"Package": module.ROOT, "Action": "pass"})], ["TestA"]), (["not-json"], ["TestA"])]:
            with self.assertRaises(ValueError):
                verify.verify(bad, expected)

    def test_json_rejects_wrong_and_missing_package(self):
        for event in ({"Action": "pass"}, {"Action": "pass", "Package": "other/package"}):
            with self.assertRaisesRegex(ValueError, "wrong or missing package"):
                verify.verify([json.dumps(event)], ["TestA"])

    def test_all_skipped_fails_and_failure_diagnostics_are_bounded(self):
        def line(action, name="", output=""):
            return json.dumps({"Package": module.ROOT, "Action": action, "Test": name, "Output": output})
        with self.assertRaisesRegex(ValueError, "all selected tests skipped.*TestA"):
            verify.verify([line("run", "TestA"), line("skip", "TestA"), line("pass")], ["TestA"])
        events = [line("run", "TestA")] + [line("output", "TestA", "details" * 300)] * 100 + [line("fail", "TestA"), line("fail")]
        with self.assertRaises(ValueError) as exc:
            verify.verify(events, ["TestA"])
        self.assertIn("fail TestA", str(exc.exception))
        self.assertLess(len(str(exc.exception)), 82000)

    def test_summary_rejects_incomplete_fork_jobs(self):
        workflow = (HERE.parent / "mac-regression.yml").read_text()
        block = workflow.split("          # Fail closed: every tier", 1)[1].split('          exit "$fail"', 1)[0]
        script = "# Fail closed: every tier" + block + '          exit "$fail"'
        with tempfile.TemporaryDirectory() as tmp:
            base = os.environ.copy()
            base.update({"RUN_SMOKE": "true", "RUN_FULL": "false", "RUN_REVIEW_FORMULAS": "false", "QUALITY": "success", "QUALITY_FORK_A": "success", "QUALITY_FORK_B": "success", "QUALITY_FORK_POST": "success", "UNIT": "success", "CMD_GC": "success", "ACCEPTANCE_PLAN": "success", "ACCEPTANCE_FORK": "success", "ACCEPTANCE_CONTRACTS": "success", "UNIT_PLAN": "success", "UNIT_FORK": "success", "REPOSITORY_OWNER_ID": "1", "REASON": "fixture", "GITHUB_STEP_SUMMARY": str(pathlib.Path(tmp) / "summary")})
            self.assertEqual(subprocess.run(["bash", "-c", script], env=base, capture_output=True).returncode, 0)
            for key in ("QUALITY_FORK_A", "QUALITY_FORK_B", "QUALITY_FORK_POST", "ACCEPTANCE_PLAN", "ACCEPTANCE_FORK", "ACCEPTANCE_CONTRACTS", "UNIT_PLAN", "UNIT_FORK"):
                for result in ("skipped", "cancelled", "failure", ""):
                    env = dict(base, **{key: result})
                    self.assertNotEqual(subprocess.run(["bash", "-c", script], env=env, capture_output=True).returncode, 0, (key, result))

    def test_identity_rejects_failed_make_and_wrong_platform(self):
        with tempfile.TemporaryDirectory() as tmp:
            commands = {"git": "printf '%040d\\n' 1", "uname": "echo Darwin arm64", "go": "echo go version go1.27.4 darwin/arm64", "make": "printf 'darwin\\narm64\\n1\\n'"}
            for name, body in commands.items():
                path = pathlib.Path(tmp) / name
                path.write_text("#!/bin/sh\n" + body + "\n")
                path.chmod(0o755)
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"])
            identity = HERE / "mac_acceptance_identity.sh"
            self.assertEqual(subprocess.run(["bash", str(identity)], env=env, capture_output=True).returncode, 0)
            (pathlib.Path(tmp) / "make").write_text("#!/bin/sh\nexit 1\n")
            self.assertNotEqual(subprocess.run(["bash", str(identity)], env=env, capture_output=True).returncode, 0)
            (pathlib.Path(tmp) / "make").write_text("#!/bin/sh\nprintf 'linux\\narm64\\n1\\n'\n")
            self.assertNotEqual(subprocess.run(["bash", str(identity)], env=env, capture_output=True).returncode, 0)

    def test_lint_verbose_is_fork_only_and_keeps_canonical_argv(self):
        workflow = (HERE.parent / "mac-regression.yml").read_text()
        self.assertIn("LINT_FLAGS: ${{ github.repository_owner_id != '255961667' && '--verbose' || '' }}", workflow)
        root = HERE.resolve().parents[2]
        command = ["make", "-n", "lint-golangci", "GOLANGCI_LINT=/bin/true"]
        canonical = subprocess.check_output(command, cwd=root, text=True).splitlines()[-1]
        fork = subprocess.check_output(command + ["LINT_FLAGS=--verbose"], cwd=root, text=True).splitlines()[-1]
        self.assertIn("/bin/true run  ./...", canonical)
        self.assertEqual(fork, canonical.replace("/bin/true run  ./...", "/bin/true run --verbose ./..."))

    def test_real_make_dollar_round_trip(self):
        with tempfile.TemporaryDirectory() as tmp:
            go = pathlib.Path(tmp) / "go"
            go.write_text('#!/bin/sh\nif [ "$1" = env ]; then exit 0; fi\nprintf "ARG:%s\\n" "$@"\n')
            go.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = tmp + os.pathsep + env["PATH"]
            root = HERE.resolve().parents[2]
            output = subprocess.check_output(["make", "-s", "test-acceptance-go", "ACCEPTANCE_GO_TEST_PACKAGES=./test/acceptance", "ACCEPTANCE_GO_TEST_FLAGS=-count=1 -json -run '^(TestA|ExampleB)$$'"], cwd=root, env=env, text=True)
            self.assertIn("ARG:^(TestA|ExampleB)$\n", output)
            self.assertIn("ARG:-count=1\n", output)


if __name__ == "__main__":
    unittest.main()
